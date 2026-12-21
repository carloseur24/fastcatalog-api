/**
 * Firestore → NDJSON snapshot.
 *
 * One-off migration tool. It reads every collection once, writes one NDJSON
 * file per collection plus a manifest, and is resumable: if the daily read
 * quota dies mid-run, re-run with --resume and it continues from the last
 * document id instead of starting over.
 *
 * Read-only by construction: the only Firestore calls are listCollections and
 * paged gets.
 *
 *   tsx --env-file=.env tools/firestore-snapshot.ts --out /tmp/fc-snapshot
 *   tsx --env-file=.env tools/firestore-snapshot.ts --out /tmp/fc-snapshot --resume
 */
import { createHash } from 'node:crypto';
import {
  appendFileSync,
  createWriteStream,
  existsSync,
  mkdirSync,
  readFileSync,
  readdirSync,
  statSync,
  writeFileSync,
} from 'node:fs';
import { join } from 'node:path';
import { cert, getApps, initializeApp } from 'firebase-admin/app';
import { getFirestore } from 'firebase-admin/firestore';
import type { DocumentData, QueryDocumentSnapshot } from 'firebase-admin/firestore';

/** Ephemeral queue: not worth a single read during migration. */
const SKIP_COLLECTIONS = new Set(['jobs']);
const PAGE_SIZE = 300;
const MAX_RETRIES = 5;

interface CollectionProgress {
  lastId: string | null;
  count: number;
  complete: boolean;
  sha256?: string;
}

interface Manifest {
  project: string;
  startedAt: string;
  finishedAt: string | null;
  collections: Record<string, CollectionProgress>;
}

function parseArgs(argv: string[]) {
  const args = { out: '', resume: false };
  for (let i = 0; i < argv.length; i += 1) {
    if (argv[i] === '--out') {
      args.out = argv[i + 1] ?? '';
      i += 1;
    } else if (argv[i] === '--resume') {
      args.resume = true;
    }
  }
  if (!args.out) {
    throw new Error('usage: firestore-snapshot --out <dir> [--resume]');
  }
  return args;
}

/** Converts Firestore-specific values into plain JSON the Go migrator can read. */
function toJSONSafe(value: unknown): unknown {
  if (value === null || value === undefined) return null;
  if (Array.isArray(value)) return value.map(toJSONSafe);
  if (typeof value === 'object') {
    const anyValue = value as Record<string, unknown>;
    if (typeof anyValue.toDate === 'function' && typeof anyValue.seconds === 'number') {
      return { $timestamp: (anyValue.toDate as () => Date)().toISOString() };
    }
    if (typeof anyValue.path === 'string' && anyValue.firestore) {
      return { $ref: anyValue.path };
    }
    if (typeof anyValue.latitude === 'number' && typeof anyValue.longitude === 'number') {
      return { $geo: [anyValue.latitude, anyValue.longitude] };
    }
    if (typeof Buffer !== 'undefined' && Buffer.isBuffer(value)) {
      return { $bytes: (value as Buffer).toString('base64') };
    }
    const out: Record<string, unknown> = {};
    for (const [key, nested] of Object.entries(anyValue)) {
      out[key] = toJSONSafe(nested);
    }
    return out;
  }
  return value;
}

function lineFor(doc: QueryDocumentSnapshot): string {
  return `${JSON.stringify({ $id: doc.id, $path: doc.ref.path, ...(toJSONSafe(doc.data()) as object) })}\n`;
}

async function withRetry<T>(label: string, fn: () => Promise<T>): Promise<T> {
  let attempt = 0;
  for (;;) {
    try {
      return await fn();
    } catch (error) {
      attempt += 1;
      const message = error instanceof Error ? error.message : String(error);
      const quota = /RESOURCE_EXHAUSTED|quota/i.test(message);
      if (attempt >= MAX_RETRIES) {
        throw new Error(`${label} failed after ${attempt} attempts: ${message}`);
      }
      if (quota) {
        throw new Error(
          `${label}: read quota exhausted. Re-run with --resume after the reset.\n${message}`,
        );
      }
      const waitMs = Math.min(30_000, 2 ** attempt * 500);
      console.warn(`  retry ${attempt}/${MAX_RETRIES} in ${waitMs}ms: ${message}`);
      await new Promise((resolve) => setTimeout(resolve, waitMs));
    }
  }
}

function fileHash(path: string): string {
  const hash = createHash('sha256');
  hash.update(readFileSync(path));
  return hash.digest('hex');
}

function countLines(path: string): number {
  if (!existsSync(path)) return 0;
  const content = readFileSync(path, 'utf8');
  if (!content) return 0;
  return content.split('\n').filter(Boolean).length;
}

async function main() {
  const args = parseArgs(process.argv.slice(2));
  const outDir = args.out;
  mkdirSync(outDir, { recursive: true });

  const projectId = process.env.FIRESTORE_PROJECT_ID;
  const clientEmail = process.env.FIRESTORE_CLIENT_EMAIL;
  const privateKey = process.env.FIRESTORE_PRIVATE_KEY?.replace(/\\n/g, '\n');
  if (!projectId || !clientEmail || !privateKey) {
    throw new Error(
      'FIRESTORE_PROJECT_ID, FIRESTORE_CLIENT_EMAIL and FIRESTORE_PRIVATE_KEY are required',
    );
  }

  if (!getApps().length) {
    initializeApp({ credential: cert({ projectId, clientEmail, privateKey }) });
  }
  const db = getFirestore();

  const manifestPath = join(outDir, 'manifest.json');
  let manifest: Manifest;

  if (existsSync(manifestPath)) {
    if (!args.resume) {
      throw new Error(`${manifestPath} exists; pass --resume to continue or choose another --out`);
    }
    manifest = JSON.parse(readFileSync(manifestPath, 'utf8')) as Manifest;
    console.log(`resuming snapshot of ${manifest.project}`);
  } else {
    manifest = {
      project: projectId,
      startedAt: new Date().toISOString(),
      finishedAt: null,
      collections: {},
    };
  }

  const collectionIds = (await db.listCollections()).map((c) => c.id).sort();
  console.log(`collections: ${collectionIds.join(', ') || '(none)'}`);

  for (const name of collectionIds) {
    if (SKIP_COLLECTIONS.has(name)) {
      console.log(`- ${name}: skipped (ephemeral)`);
      continue;
    }

    const progress = manifest.collections[name] ?? { lastId: null, count: 0, complete: false };
    const file = join(outDir, `${name}.ndjson`);

    if (progress.complete) {
      progress.count = countLines(file);
      progress.sha256 = fileHash(file);
      manifest.collections[name] = progress;
      console.log(`- ${name}: already complete (${progress.count} docs)`);
      continue;
    }

    if (!progress.lastId && existsSync(file)) {
      throw new Error(`${file} exists but progress has no cursor; refusing to append blindly`);
    }

    console.log(`- ${name}: reading${progress.lastId ? ` after ${progress.lastId}` : ''}`);
    let query = db.collection(name).orderBy('__name__').limit(PAGE_SIZE);
    if (progress.lastId) {
      query = query.startAfter(progress.lastId);
    }

    let page = 0;
    for (;;) {
      const snapshot = await withRetry(`${name} page ${page + 1}`, () => query.get());
      if (snapshot.empty) break;

      const chunk = snapshot.docs.map(lineFor).join('');
      appendFileSync(file, chunk);

      const last = snapshot.docs[snapshot.docs.length - 1];
      progress.lastId = last.id;
      progress.count += snapshot.docs.length;
      page += 1;

      // Persist the cursor after every page so a crash costs at most one page.
      manifest.collections[name] = progress;
      writeFileSync(manifestPath, JSON.stringify(manifest, null, 2));

      process.stdout.write(`\r  ${name}: ${progress.count} docs (page ${page})`);
      if (snapshot.docs.length < PAGE_SIZE) break;

      query = db.collection(name).orderBy('__name__').startAfter(last.id).limit(PAGE_SIZE);
    }
    process.stdout.write('\n');

    progress.complete = true;
    progress.count = countLines(file);
    progress.sha256 = fileHash(file);
    manifest.collections[name] = progress;
    writeFileSync(manifestPath, JSON.stringify(manifest, null, 2));
  }

  manifest.finishedAt = new Date().toISOString();
  writeFileSync(manifestPath, JSON.stringify(manifest, null, 2));

  const total = Object.values(manifest.collections).reduce((sum, c) => sum + c.count, 0);
  console.log(
    `\nsnapshot complete: ${total} documents across ${Object.keys(manifest.collections).length} collections`,
  );
  console.log(`manifest: ${manifestPath}`);
  console.log(`files: ${readdirSync(outDir).filter((f) => f.endsWith('.ndjson')).length}`);
  console.log(
    `bytes: ${readdirSync(outDir).reduce((sum, f) => sum + statSync(join(outDir, f)).size, 0)}`,
  );
}

main().catch((error) => {
  console.error('\nsnapshot failed:', error instanceof Error ? error.message : error);
  process.exit(1);
});
