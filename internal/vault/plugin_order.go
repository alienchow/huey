package vault

import (
	"fmt"
	"strings"
)

// pluginTableName maps a validated pluginType to its hardcoded SQLite table name.
func pluginTableName(pluginType string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(pluginType)) {
	case "parser":
		return "import_parsers", nil
	case "hook":
		return "automation_hooks", nil
	case "price_fetcher":
		return "price_fetchers", nil
	default:
		return "", fmt.Errorf("invalid pluginType %q (expected parser, hook, or price_fetcher)", pluginType)
	}
}

// ReorderPlugin moves a plugin (parser, hook, or price_fetcher) to targetIndex (0-based,
// post-removal) within its budget and re-normalizes sort_order (0, 1, 2, ...) atomically.
func (v *Vault) ReorderPlugin(budgetID, pluginType, pluginID string, targetIndex int) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	pluginID = strings.TrimSpace(pluginID)
	if budgetID == "" {
		return fmt.Errorf("budgetId is required")
	}
	if pluginID == "" {
		return fmt.Errorf("pluginId is required")
	}
	table, err := pluginTableName(pluginType)
	if err != nil {
		return err
	}

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.Query(
		"SELECT id FROM "+table+" WHERE budget_id = ? ORDER BY sort_order ASC, lower(name) ASC, id ASC", //nolint:gosec // allowlisted table name and parameterized placeholders only
		budgetID,
	)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ordered []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ordered = append(ordered, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	found := false
	siblings := make([]string, 0, len(ordered))
	for _, id := range ordered {
		if id == pluginID {
			found = true
			continue
		}
		siblings = append(siblings, id)
	}
	if !found {
		return fmt.Errorf("%s not found", strings.ToLower(strings.TrimSpace(pluginType)))
	}

	if targetIndex < 0 {
		targetIndex = 0
	}
	if targetIndex > len(siblings) {
		targetIndex = len(siblings)
	}

	reordered := make([]string, 0, len(ordered))
	reordered = append(reordered, siblings[:targetIndex]...)
	reordered = append(reordered, pluginID)
	reordered = append(reordered, siblings[targetIndex:]...)

	updateSQL := "UPDATE " + table + " SET sort_order = ? WHERE id = ? AND budget_id = ?" //nolint:gosec // allowlisted table name and parameterized placeholders only
	for i, id := range reordered {
		if _, err := tx.Exec(updateSQL, i, id, budgetID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SortPlugins sorts all plugins of pluginType (parser, hook, or price_fetcher) in budgetID
// alphabetically by case-insensitive name ("asc" for A-Z, "desc" for Z-A) and persists
// normalized sort_order (0, 1, 2, ...) atomically.
func (v *Vault) SortPlugins(budgetID, pluginType, direction string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return fmt.Errorf("budgetId is required")
	}
	table, err := pluginTableName(pluginType)
	if err != nil {
		return err
	}

	var selectSQL string
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case "asc":
		selectSQL = "SELECT id FROM " + table + " WHERE budget_id = ? ORDER BY lower(name) ASC, name ASC, id ASC"
	case "desc":
		selectSQL = "SELECT id FROM " + table + " WHERE budget_id = ? ORDER BY lower(name) DESC, name DESC, id DESC"
	default:
		return fmt.Errorf("invalid direction %q (expected asc or desc)", direction)
	}

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.Query(selectSQL, budgetID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ordered []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ordered = append(ordered, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	updateSQL := "UPDATE " + table + " SET sort_order = ? WHERE id = ? AND budget_id = ?" //nolint:gosec // allowlisted table name and parameterized placeholders only
	for i, id := range ordered {
		if _, err := tx.Exec(updateSQL, i, id, budgetID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
