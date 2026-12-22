package workers

import (
	"regexp"
	"sort"
	"strconv"
	"time"
)

const (
	renditionQuality   = 78
	metaHeroWidth      = 800
	metaHeroQuality    = 82
	optimizedFolder    = "_optimized"
	webpExtension      = ".webp"
	metaHeroExtension  = "-hero.jpg"
	manifestHeaderLine = "original_id,original_name,original_modified,skus,w200_id,w400_id,w800_id,hero_jpg_id,original_bytes,w400_bytes,status"
)

var renditionWidths = []int{200, 400, 800}

type original struct {
	ID           string
	Name         string
	Folder       string
	Size         int64
	Mime         string
	ModifiedTime string
}

type renditionExisting struct {
	ID           string
	Name         string
	ModifiedTime string
}

type renditionFile struct {
	ID           string
	ModifiedTime string
}

type renditionState struct {
	widths map[string]map[int]renditionFile
	heroes map[string]renditionFile
}

type widthEdit struct {
	width    int
	existing *renditionFile
}

type heroEdit struct {
	existing *renditionFile
}

type staleTask struct {
	original original
	widths   []widthEdit
	hero     *heroEdit
}

var (
	webpNamePattern = regexp.MustCompile(`^([a-zA-Z0-9_-]{10,50})-w(\d+)\.webp$`)
	heroNamePattern = regexp.MustCompile(`^([a-zA-Z0-9_-]{10,50})-hero\.jpg$`)
)

func renditionFileName(originalID string, width int) string {
	return originalID + "-w" + strconv.Itoa(width) + webpExtension
}

func metaHeroFileName(originalID string) string {
	return originalID + metaHeroExtension
}

func originalIDFromRenditionFile(name string) string {
	if match := webpNamePattern.FindStringSubmatch(name); len(match) == 3 {
		return match[1]
	}
	if match := heroNamePattern.FindStringSubmatch(name); len(match) == 2 {
		return match[1]
	}
	return ""
}

func indexRenditionState(entries []renditionExisting) renditionState {
	state := renditionState{
		widths: make(map[string]map[int]renditionFile),
		heroes: make(map[string]renditionFile),
	}
	for _, entry := range entries {
		if match := webpNamePattern.FindStringSubmatch(entry.Name); len(match) == 3 {
			width, err := strconv.Atoi(match[2])
			if err != nil {
				continue
			}
			byWidth := state.widths[match[1]]
			if byWidth == nil {
				byWidth = make(map[int]renditionFile)
				state.widths[match[1]] = byWidth
			}
			byWidth[width] = renditionFile{ID: entry.ID, ModifiedTime: entry.ModifiedTime}
			continue
		}
		if match := heroNamePattern.FindStringSubmatch(entry.Name); len(match) == 2 {
			state.heroes[match[1]] = renditionFile{ID: entry.ID, ModifiedTime: entry.ModifiedTime}
		}
	}
	return state
}

func predates(renditionTime, originalTime string) bool {
	rendition, err := time.Parse(time.RFC3339Nano, renditionTime)
	if err != nil {
		return false
	}
	originalTimeParsed, err := time.Parse(time.RFC3339Nano, originalTime)
	if err != nil {
		return false
	}
	return rendition.Before(originalTimeParsed)
}

func staleRenditions(originals []original, state renditionState, refresh bool) []staleTask { //nolint:unparam // tests exercise refresh=false and true
	var tasks []staleTask
	for _, orig := range originals {
		present := state.widths[orig.ID]
		var widths []widthEdit
		for _, width := range renditionWidths {
			file, exists := present[width]
			if !exists {
				widths = append(widths, widthEdit{width: width})
				continue
			}
			if refresh && predates(file.ModifiedTime, orig.ModifiedTime) {
				copyFile := file
				widths = append(widths, widthEdit{width: width, existing: &copyFile})
			}
		}
		var hero *heroEdit
		if heroFile, exists := state.heroes[orig.ID]; !exists {
			hero = &heroEdit{}
		} else if refresh && predates(heroFile.ModifiedTime, orig.ModifiedTime) {
			copyFile := heroFile
			hero = &heroEdit{existing: &copyFile}
		}
		if len(widths) > 0 || hero != nil {
			tasks = append(tasks, staleTask{original: orig, widths: widths, hero: hero})
		}
	}
	return tasks
}

func orphanRenditions(entries []renditionExisting, present map[string]bool) []renditionExisting {
	var orphans []renditionExisting
	for _, entry := range entries {
		origID := originalIDFromRenditionFile(entry.Name)
		if origID != "" && !present[origID] {
			orphans = append(orphans, entry)
		}
	}
	return orphans
}

func duplicateTargets(names []string) []string {
	seen := make(map[string]bool)
	dupes := make(map[string]bool)
	for _, name := range names {
		if seen[name] {
			dupes[name] = true
		}
		seen[name] = true
	}
	out := make([]string, 0, len(dupes))
	for name := range dupes {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
