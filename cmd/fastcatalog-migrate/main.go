// Command fastcatalog-migrate owns schema migrations, tenant bootstrap and the
// Firestore import.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	authpostgres "github.com/carloseur24/fastcatalog-api/internal/auth/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/config"
	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/migrate"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if errors.Is(err, errVerifyFailed) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

// errVerifyFailed signals a completed verification with a non-OK report. It
// lets run() unwind its deferred cleanup before main chooses exit code 2.
var errVerifyFailed = errors.New("verification failed")

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}

	// `api-token` owns its own subcommand flag set, so it must be dispatched
	// before the shared flags parse the subcommand as a positional argument.
	if args[0] == "api-token" {
		return runAPIToken(args[1:])
	}

	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	dsn := flags.String("dsn", "", "database URL (defaults to FC_DATABASE_URL)")
	snapshotDir := flags.String("snapshot", "", "snapshot directory produced by tools/firestore-snapshot.ts")
	dryRun := flags.Bool("dry-run", false, "roll the migration back at the end")
	asJSON := flags.Bool("json", false, "print the report as JSON")
	tenantSlug := flags.String("tenant", "", "tenant slug (defaults to FC_TENANT_SLUG)")
	email := flags.String("email", "", "owner email (bootstrap)")
	password := flags.String("password", "", "owner password (bootstrap; prefer FC_BOOTSTRAP_PASSWORD)")
	name := flags.String("name", "", "owner display name (bootstrap)")
	role := flags.String("role", "owner", "role for the bootstrapped user")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}

	ctx := context.Background()

	switch command {
	case "up", "down", "status":
		databaseURL, err := resolveDSN(*dsn)
		if err != nil {
			return err
		}
		switch command {
		case "up":
			return db.MigrateUp(ctx, databaseURL)
		case "down":
			return db.MigrateDown(ctx, databaseURL)
		default:
			return db.MigrateStatus(ctx, databaseURL)
		}
	}

	if command == "inspect" {
		if *snapshotDir == "" {
			return errors.New("inspect requires --snapshot")
		}
		snapshot, err := migrate.OpenSnapshot(*snapshotDir)
		if err != nil {
			return err
		}
		report, err := migrate.Inspect(snapshot)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(report)
		}
		printInspect(report)
		return nil
	}

	databaseURL, err := resolveDSN(*dsn)
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer pool.Close()

	slug, err := resolveSlug(*tenantSlug)
	if err != nil {
		return err
	}

	if command == "bootstrap" {
		return bootstrap(ctx, pool, slug, *email, *name, *password, *role)
	}

	if *snapshotDir == "" {
		return fmt.Errorf("%s requires --snapshot", command)
	}
	snapshot, err := migrate.OpenSnapshot(*snapshotDir)
	if err != nil {
		return err
	}

	tenantID, err := lookupTenant(ctx, pool, slug)
	if err != nil {
		return err
	}

	switch command {
	case "plan":
		result, err := migrate.Apply(ctx, pool, tenantID, snapshot, true)
		if err != nil {
			return err
		}
		return printJSON(result)
	case "apply":
		result, err := migrate.Apply(ctx, pool, tenantID, snapshot, *dryRun)
		if err != nil {
			return err
		}
		return printJSON(result)
	case "delta":
		result, err := migrate.Delta(ctx, pool, tenantID, snapshot)
		if err != nil {
			return err
		}
		return printJSON(result)
	case "verify":
		report, err := migrate.Verify(ctx, pool, tenantID, snapshot)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(report)
		}
		printVerify(report)
		if !report.OK {
			return errVerifyFailed
		}
		return nil
	default:
		return usage()
	}
}

func bootstrap(ctx context.Context, pool *pgxpool.Pool, slug, email, name, password, role string) error {
	if strings.TrimSpace(email) == "" {
		return errors.New("bootstrap requires --email")
	}
	if password == "" {
		password = os.Getenv("FC_BOOTSTRAP_PASSWORD")
	}
	if password == "" {
		return errors.New("bootstrap requires --password or FC_BOOTSTRAP_PASSWORD")
	}

	parsedRole, err := auth.ParseRole(role)
	if err != nil {
		return err
	}

	tenantID, err := ensureTenant(ctx, pool, slug)
	if err != nil {
		return err
	}

	userID, err := auth.NewService(authpostgres.NewStore(pool)).CreateUser(ctx, tenantID, email, name, password, parsedRole)
	if err != nil {
		return err
	}

	return printJSON(map[string]string{
		"tenant_id": tenantID.String(),
		"user_id":   userID.String(),
		"email":     email,
		"role":      parsedRole.String(),
	})
}

func ensureTenant(ctx context.Context, pool *pgxpool.Pool, slug string) (uuid.UUID, error) {
	var id uuid.UUID
	err := pool.QueryRow(ctx, `SELECT id FROM tenants WHERE slug = $1`, slug).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, fmt.Errorf("lookup tenant: %w", err)
	}

	id = uuid.New()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, $2, $3)`,
		id, slug, capitalize(slug)); err != nil {
		return uuid.Nil, fmt.Errorf("create tenant: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenant_state (tenant_id) VALUES ($1)`, id); err != nil {
		return uuid.Nil, fmt.Errorf("create tenant state: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func resolveDSN(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	cfg, err := config.Load()
	if err != nil {
		return "", err
	}
	return cfg.DatabaseURL, nil
}

func resolveSlug(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	cfg, err := config.Load()
	if err != nil {
		return "", err
	}
	return cfg.TenantSlug, nil
}

func capitalize(value string) string {
	if value == "" {
		return value
	}
	return strings.ToUpper(value[:1]) + value[1:]
}

func lookupTenant(ctx context.Context, pool *pgxpool.Pool, slug string) (uuid.UUID, error) {
	var id uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM tenants WHERE slug = $1`, slug).Scan(&id); err != nil {
		return uuid.Nil, fmt.Errorf("tenant %q: %w", slug, err)
	}
	return id, nil
}

func printJSON(value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(raw))
	return nil
}

func printInspect(report *migrate.InspectReport) {
	fmt.Printf("project: %s\n", report.Project)
	fmt.Printf("documents: %d\n\n", report.Total)
	for name, collection := range report.Collections {
		status := "ok"
		if !collection.HashOK {
			status = "hash-mismatch"
		}
		fmt.Printf("%-18s %5d docs  %s\n", name, collection.Count, status)
	}
	if len(report.Issues) > 0 {
		fmt.Println("\nissues:")
		for _, issue := range report.Issues {
			fmt.Printf("  - %s\n", issue)
		}
	}
}

func printVerify(report *migrate.VerifyReport) {
	for _, check := range report.Checks {
		mark := "ok"
		if !check.OK {
			mark = "FAIL"
		}
		fmt.Printf("%-4s %-26s expected %s, got %s\n", mark, check.Name, check.Expected, check.Actual)
	}
	if report.OK {
		fmt.Println("\nverification passed")
	} else {
		fmt.Println("\nverification failed")
	}
}

// runAPIToken owns the application-token registry commands. Tokens are shown
// exactly once at creation; list/revoke never print the secret or its hash.
func runAPIToken(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: fastcatalog-migrate api-token create|rotate|list|revoke [flags]")
	}

	subcommand := args[0]
	flags := flag.NewFlagSet("api-token "+subcommand, flag.ContinueOnError)
	dsn := flags.String("dsn", "", "database URL (defaults to FC_DATABASE_URL)")
	tenantSlug := flags.String("tenant", "", "tenant slug (defaults to FC_TENANT_SLUG)")
	name := flags.String("name", "", "application name")
	scopes := flags.String("scopes", "", "comma-separated scopes (create/rotate)")
	expiresAt := flags.String("expires-at", "", "RFC3339 expiry (create/rotate; optional)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}

	switch subcommand {
	case "create", "rotate", "grant", "list", "revoke":
	default:
		return fmt.Errorf("unknown api-token command %q", subcommand)
	}

	databaseURL, err := resolveDSN(*dsn)
	if err != nil {
		return err
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer pool.Close()

	slug, err := resolveSlug(*tenantSlug)
	if err != nil {
		return err
	}
	tenantID, err := lookupTenant(ctx, pool, slug)
	if err != nil {
		return err
	}

	service := auth.NewService(authpostgres.NewStore(pool))

	switch subcommand {
	case "create":
		if strings.TrimSpace(*name) == "" {
			return errors.New("api-token create requires --name")
		}
		var expiry *time.Time
		if *expiresAt != "" {
			parsed, err := time.Parse(time.RFC3339, *expiresAt)
			if err != nil {
				return fmt.Errorf("--expires-at: %w", err)
			}
			expiry = &parsed
		}
		token, record, err := service.CreateAPIToken(ctx, tenantID, *name, splitScopes(*scopes), expiry)
		if err != nil {
			return err
		}
		fmt.Printf("created API token %q for tenant %s\n", record.Name, slug)
		fmt.Printf("scopes: %s\n", strings.Join(record.Scopes, ", "))
		if record.ExpiresAt != nil {
			fmt.Printf("expires: %s\n", record.ExpiresAt.Format(time.RFC3339))
		}
		fmt.Println("token (shown once; store it now):")
		fmt.Println(token)
		return nil

	case "rotate":
		if strings.TrimSpace(*name) == "" {
			return errors.New("api-token rotate requires --name")
		}
		var expiry *time.Time
		if *expiresAt != "" {
			parsed, err := time.Parse(time.RFC3339, *expiresAt)
			if err != nil {
				return fmt.Errorf("--expires-at: %w", err)
			}
			expiry = &parsed
		}
		token, record, err := service.RotateAPIToken(ctx, tenantID, *name, splitScopes(*scopes), expiry)
		if err != nil {
			return err
		}
		fmt.Printf("rotated API token %q for tenant %s\n", record.Name, slug)
		fmt.Printf("scopes: %s\n", strings.Join(record.Scopes, ", "))
		fmt.Println("token (shown once; store it now):")
		fmt.Println(token)
		return nil

	case "grant":
		if strings.TrimSpace(*name) == "" {
			return errors.New("api-token grant requires --name")
		}
		record, changed, err := service.GrantAPITokenScopes(ctx, tenantID, *name, splitScopes(*scopes))
		if err != nil {
			return err
		}
		if changed {
			fmt.Printf("granted scopes on API token %q for tenant %s\n", record.Name, slug)
		} else {
			fmt.Printf("API token %q already has the requested scopes for tenant %s\n", record.Name, slug)
		}
		fmt.Printf("scopes: %s\n", strings.Join(record.Scopes, ", "))
		return nil

	case "list":
		tokens, err := service.ListAPITokens(ctx, tenantID)
		if err != nil {
			return err
		}
		printAPITokens(tokens)
		return nil

	default: // revoke
		if strings.TrimSpace(*name) == "" {
			return errors.New("api-token revoke requires --name")
		}
		revoked, err := service.RevokeAPIToken(ctx, tenantID, *name)
		if err != nil {
			return err
		}
		if !revoked {
			return fmt.Errorf("API token %q not found or already revoked", *name)
		}
		fmt.Printf("revoked API token %q\n", *name)
		return nil
	}
}

func splitScopes(raw string) []string {
	parts := strings.Split(raw, ",")
	scopes := make([]string, 0, len(parts))
	for _, part := range parts {
		if scope := strings.TrimSpace(part); scope != "" {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}

func printAPITokens(tokens []auth.APITokenRecord) {
	if len(tokens) == 0 {
		fmt.Println("no API tokens")
		return
	}
	writer := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(writer, "NAME\tSCOPES\tCREATED\tEXPIRES\tSTATUS")
	for _, token := range tokens {
		status := "active"
		switch {
		case token.RevokedAt != nil:
			status = "revoked"
		case token.ExpiresAt != nil && !token.ExpiresAt.After(time.Now()):
			status = "expired"
		}
		expires := "never"
		if token.ExpiresAt != nil {
			expires = token.ExpiresAt.Format("2006-01-02 15:04")
		}
		_, _ = fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n",
			token.Name,
			strings.Join(token.Scopes, ","),
			token.CreatedAt.Format("2006-01-02 15:04"),
			expires,
			status,
		)
	}
	_ = writer.Flush()
}

func usage() error {
	return errors.New(`usage: fastcatalog-migrate <command> [flags]

schema:
  up | down | status            apply, roll back or print migrations

setup:
  bootstrap --email E [--name N] [--role owner]
                                create the tenant if needed and its first user
  api-token create --name N --scopes S [--expires-at RFC3339]
                                create a scoped server-to-server token (shown once)
  api-token rotate --name N --scopes S [--expires-at RFC3339]
                                replace a token secret in place (shown once)
  api-token grant --name N --scopes S
                                add scopes to an active token, keeping its secret
  api-token list               list application tokens (never prints secrets)
  api-token revoke --name N    revoke an application token

snapshot:
  inspect --snapshot DIR        describe the snapshot and flag bad data
  plan    --snapshot DIR        dry run the import (rolls back)
  apply   --snapshot DIR        import into PostgreSQL
  delta   --snapshot DIR        apply a newer snapshot (retire what vanished)
  verify  --snapshot DIR        compare PostgreSQL against the snapshot

common flags: --dsn URL, --tenant SLUG, --json

Produce the snapshot once with:
  tsx --env-file=.env tools/firestore-snapshot.ts --out /tmp/fc-snapshot`)
}
