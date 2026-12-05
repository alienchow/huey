package ynab4

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// EnvYNABDir overrides the default classic YNAB4 search locations for isolated testing/UAT.
const EnvYNABDir = "HUEY_YNAB_DIR"

// DetectedYNAB describes a classic YNAB4 budget bundle discovered on disk.
type DetectedYNAB struct {
	Path             string `json:"path"`
	Name             string `json:"name"`
	CurrencyCode     string `json:"currencyCode"`
	CurrencyLocale   string `json:"currencyLocale"`
	AccountCount     int    `json:"accountCount"`
	CategoryCount    int    `json:"categoryCount"`
	TransactionCount int    `json:"transactionCount"`
	EarliestDate     string `json:"earliestDate"`
	LatestDate       string `json:"latestDate"`
	ModifiedAt       string `json:"modifiedAt"`
	AlreadyImported  bool   `json:"alreadyImported"`
}

func expandHomePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func canonicalPath(p string) string {
	expanded := expandHomePath(p)
	if expanded == "" {
		return ""
	}
	clean := filepath.Clean(expanded)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	}
	return clean
}

func isYNAB4BundleDir(dir string) bool {
	if !strings.HasSuffix(strings.ToLower(filepath.Base(dir)), ".ynab4") {
		return false
	}
	st, err := os.Stat(filepath.Join(dir, "Budget.ymeta"))
	return err == nil && !st.IsDir()
}

// PreviewBundle parses a single classic .ynab4 bundle and returns summary metadata.
func PreviewBundle(bundlePath string, importedPaths []string) (*DetectedYNAB, error) {
	canon := canonicalPath(bundlePath)
	if canon == "" {
		return nil, ErrMissingYMeta
	}
	st, err := os.Stat(canon)
	if err != nil || !st.IsDir() {
		return nil, ErrMissingYMeta
	}

	parsed, err := ParseBundle(canon)
	if err != nil {
		return nil, err
	}

	importedSet := make(map[string]bool, len(importedPaths))
	for _, p := range importedPaths {
		if cp := canonicalPath(p); cp != "" {
			importedSet[cp] = true
		}
	}

	modTime := st.ModTime()
	if ymSt, err := os.Stat(filepath.Join(canon, "Budget.ymeta")); err == nil && ymSt.ModTime().After(modTime) {
		modTime = ymSt.ModTime()
	}

	return &DetectedYNAB{
		Path:             canon,
		Name:             parsed.Name,
		CurrencyCode:     parsed.CurrencyCode,
		CurrencyLocale:   parsed.CurrencyLocale,
		AccountCount:     len(parsed.Accounts),
		CategoryCount:    len(parsed.Categories),
		TransactionCount: len(parsed.Transactions),
		EarliestDate:     parsed.EarliestDate,
		LatestDate:       parsed.LatestDate,
		ModifiedAt:       modTime.UTC().Format(time.RFC3339),
		AlreadyImported:  importedSet[canon],
	}, nil
}

// ScanFolder inspects either a single classic .ynab4 bundle directory or a parent folder
// containing multiple *.ynab4 bundles (e.g. ~/projects/Huey/YNAB), returning all valid bundles found.
func ScanFolder(dirPath string, importedPaths []string) ([]DetectedYNAB, error) {
	canon := canonicalPath(dirPath)
	if canon == "" {
		return nil, fmt.Errorf("folder path is required")
	}
	st, err := os.Stat(canon)
	if err != nil || !st.IsDir() {
		return nil, fmt.Errorf("folder not found: %s", dirPath)
	}

	if isYNAB4BundleDir(canon) {
		preview, err := PreviewBundle(canon, importedPaths)
		if err != nil {
			return nil, err
		}
		return []DetectedYNAB{*preview}, nil
	}

	scanImmediate := func(parent string) []DetectedYNAB {
		entries, err := os.ReadDir(parent)
		if err != nil {
			return nil
		}
		var found []DetectedYNAB
		seen := make(map[string]struct{})
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			if !strings.HasSuffix(strings.ToLower(e.Name()), ".ynab4") {
				continue
			}
			cand := canonicalPath(filepath.Join(parent, e.Name()))
			if _, dup := seen[cand]; dup || !isYNAB4BundleDir(cand) {
				continue
			}
			seen[cand] = struct{}{}
			if preview, perr := PreviewBundle(cand, importedPaths); perr == nil {
				found = append(found, *preview)
			}
		}
		return found
	}

	results := scanImmediate(canon)
	if len(results) == 0 {
		// Convenience: if user picked a project root that contains a YNAB/ subfolder, check one level down.
		if entries, err := os.ReadDir(canon); err == nil {
			for _, e := range entries {
				if e.IsDir() && strings.EqualFold(e.Name(), "YNAB") {
					results = scanImmediate(filepath.Join(canon, e.Name()))
					if len(results) > 0 {
						break
					}
				}
			}
		}
	}

	if len(results) == 0 {
		return nil, fmt.Errorf("no classic .ynab4 budgets found in %s", dirPath)
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Name != results[j].Name {
			return results[i].Name < results[j].Name
		}
		return results[i].Path < results[j].Path
	})
	return results, nil
}

// appBundleRepoYNABDir checks if the binary is running from a dev macOS .app bundle
// (e.g. <repo>/build/bin/Huey Finance.app/Contents/MacOS/HueyFinance) and returns <repo>/YNAB if present.
func appBundleRepoYNABDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(exe)
	if !strings.Contains(filepath.ToSlash(dir), "/build/bin/") {
		return ""
	}
	cur := dir
	for i := 0; i < 6; i++ {
		if filepath.Base(cur) == "build" {
			cand := filepath.Join(filepath.Dir(cur), "YNAB")
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				return cand
			}
			return ""
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

// DetectBundles auto-detects classic .ynab4 bundles across standard local/cloud paths
// (or HUEY_YNAB_DIR when set) and returns rich preview metadata.
func DetectBundles(importedPaths []string, extraDirs ...string) []DetectedYNAB {
	var searchDirs []string

	if envDir := strings.TrimSpace(os.Getenv(EnvYNABDir)); envDir != "" {
		if envDir != "none" && envDir != "-" {
			searchDirs = append(searchDirs, envDir)
		}
	} else {
		if cwd, err := os.Getwd(); err == nil {
			searchDirs = append(searchDirs, filepath.Join(cwd, "YNAB"), cwd)
		}
		if repoYNAB := appBundleRepoYNABDir(); repoYNAB != "" {
			searchDirs = append(searchDirs, repoYNAB)
		}
		if home, err := os.UserHomeDir(); err == nil {
			searchDirs = append(searchDirs,
				filepath.Join(home, "Documents", "YNAB"),
				filepath.Join(home, "Dropbox", "YNAB"),
				filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs", "YNAB"),
			)
		}
	}
	searchDirs = append(searchDirs, extraDirs...)

	seen := make(map[string]struct{})
	results := make([]DetectedYNAB, 0)

	tryBundle := func(bundleDir string) {
		canon := canonicalPath(bundleDir)
		if canon == "" {
			return
		}
		if _, dup := seen[canon]; dup {
			return
		}
		if !isYNAB4BundleDir(canon) {
			return
		}
		seen[canon] = struct{}{}
		preview, err := PreviewBundle(canon, importedPaths)
		if err != nil {
			return
		}
		results = append(results, *preview)
	}

	for _, dir := range searchDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		if isYNAB4BundleDir(dir) {
			tryBundle(dir)
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			if strings.HasSuffix(strings.ToLower(e.Name()), ".ynab4") {
				tryBundle(filepath.Join(dir, e.Name()))
			}
		}
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Name != results[j].Name {
			return results[i].Name < results[j].Name
		}
		return results[i].Path < results[j].Path
	})

	return results
}
