package app

import (
	"encoding/json"
	"errors"
	"strings"
)

type applicationMenuGroup struct {
	Label string               `json:"label"`
	Rows  []applicationMenuRow `json:"rows"`
}

type applicationMenuRow struct {
	Label   string `json:"label,omitempty"`
	Key     string `json:"key,omitempty"`
	Token   int32  `json:"token,omitempty"`
	Checked bool   `json:"checked,omitempty"`
}

func parseApplicationMenu(snapshot string) ([]applicationMenuGroup, error) {
	var groups []applicationMenuGroup
	if err := json.Unmarshal([]byte(snapshot), &groups); err != nil || len(groups) != 3 {
		return nil, errors.New("invalid application menu groups")
	}
	tokens := make(map[int32]bool)
	for _, group := range groups {
		if strings.TrimSpace(group.Label) == "" || len(group.Rows) == 0 || len(group.Rows) > 40 {
			return nil, errors.New("invalid application menu group")
		}
		for _, row := range group.Rows {
			switch row.Key {
			case "", "n", "b", "l", ",", "\r":
			default:
				return nil, errors.New("invalid application menu shortcut")
			}
			if row.Token < 0 || (row.Token > 0 && (row.Label == "" || tokens[row.Token])) {
				return nil, errors.New("invalid application menu action")
			}
			if row.Token > 0 {
				tokens[row.Token] = true
			}
		}
	}
	return groups, nil
}

// SyncApplicationMenu publishes the renderer's localized menu and current
// action availability to the host's native menu bar.
func (a *App) SyncApplicationMenu(snapshot string) error {
	if a.ctx == nil {
		return errors.New("application menu is not ready")
	}
	if len(snapshot) > 32<<10 {
		return errors.New("application menu snapshot is too large")
	}
	groups, err := parseApplicationMenu(snapshot)
	if err != nil {
		return err
	}
	return a.syncApplicationMenu(groups)
}
