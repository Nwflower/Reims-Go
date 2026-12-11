package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// PluginAssetHandler returns the HTTP handler mounted on Wails AssetServer for
// `/plugin-assets/<runToken>/<pluginID>/<relPath>` (§7.3).
func (a *App) PluginAssetHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/plugin-assets/") {
			http.NotFound(w, r)
			return
		}
		a.mu.Lock()
		mgr := a.pluginMgr
		a.mu.Unlock()
		if mgr == nil || mgr.Assets() == nil {
			http.NotFound(w, r)
			return
		}
		mgr.Assets().ServeHTTP(w, r)
	})
}

type panelConfirmRequest struct {
	Title        string `json:"title,omitempty"`
	Message      string `json:"message"`
	ConfirmLabel string `json:"confirmLabel,omitempty"`
	CancelLabel  string `json:"cancelLabel,omitempty"`
	Danger       bool   `json:"danger,omitempty"`
}

type panelCopyRequest struct {
	Text string `json:"text"`
}

func panelTextParam(params map[string]any, key string, required bool, maxBytes int, multiline bool) (string, error) {
	raw, ok := params[key]
	if !ok || raw == nil {
		if required {
			return "", fmt.Errorf("%s is required", key)
		}
		return "", nil
	}
	value, ok := raw.(string)
	if !ok || !utf8.ValidString(value) || len(value) > maxBytes || (required && strings.TrimSpace(value) == "") {
		return "", fmt.Errorf("invalid %s", key)
	}
	for _, r := range value {
		if !unicode.IsControl(r) {
			continue
		}
		if multiline && (r == '\n' || r == '\r' || r == '\t') {
			continue
		}
		return "", fmt.Errorf("invalid control character in %s", key)
	}
	return value, nil
}

// PanelBridgeCall handles permission-checked, rate-limited, redacted Host API
// requests from sandboxed L4 iframe panels (§7.3).
func (a *App) PanelBridgeCall(pluginID, method string, params map[string]any) (any, error) {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return nil, errors.New("plugin manager not initialized")
	}
	if !mgr.Registry().HasActiveL4Surface(pluginID) {
		return nil, fmt.Errorf("plugin %q has no active panel, view, or image source", pluginID)
	}
	method, spec, known := plugin.ResolveBridgeMethod(method)
	if !known {
		return nil, fmt.Errorf("panel bridge method %q is not allowed", method)
	}
	if spec.Status != plugin.ContractStable {
		return nil, fmt.Errorf("panel bridge method %q is experimental and not available in bridgeApi %s", method, plugin.BridgeAPIVersion)
	}
	switch method {
	case "hello":
		if err := mgr.Broker().AllowRate(pluginID); err != nil {
			return nil, err
		}
		eff := mgr.CurrentLocale()
		return map[string]any{
			"bridgeApi": plugin.BridgeAPIVersion,
			"uiApi":     plugin.UIAPIVersion,
			"features":  plugin.HostFeatures(),
			"locale":    string(eff),
			"dir":       i18n.DirOf(eff),
		}, nil
	case "i18n.getBundle":
		if err := mgr.Broker().AllowRate(pluginID); err != nil {
			return nil, err
		}
		eff := mgr.CurrentLocale()
		msgs := mgr.PluginL10nBundle(pluginID, eff)
		if msgs == nil {
			msgs = map[string]string{}
		}
		return map[string]any{
			"locale":   string(eff),
			"dir":      i18n.DirOf(eff),
			"messages": msgs,
		}, nil
	case "vm.list":
		if err := mgr.Broker().Authorize(pluginID, "vm:read"); err != nil {
			return nil, err
		}
		vms, err := a.polledVMs(context.Background())
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(vms))
		for _, v := range vms {
			out = append(out, map[string]any{
				"name":  v.Name,
				"state": v.State,
			})
		}
		return out, nil
	case "ui.notify":
		title, _ := params["title"].(string)
		body, _ := params["body"].(string)
		if err := mgr.Broker().Notify(pluginID, title, body); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "command.invoke":
		if err := mgr.Broker().Authorize(pluginID, "ui:slot"); err != nil {
			return nil, err
		}
		cmdID, _ := params["command"].(string)
		cmdArgs, _ := params["args"].(map[string]any)
		mgr.Broker().Audit(pluginID, "PANEL_CMD", cmdID)
		return mgr.Registry().InvokeCommand(context.Background(), pluginID, cmdID, cmdArgs)
	case "ui.confirm":
		if err := mgr.Broker().Authorize(pluginID, spec.Permission); err != nil {
			return nil, err
		}
		req := panelConfirmRequest{}
		var err error
		if req.Title, err = panelTextParam(params, "title", false, 200, false); err != nil {
			return nil, err
		}
		if req.Message, err = panelTextParam(params, "message", true, 4000, true); err != nil {
			return nil, err
		}
		if req.ConfirmLabel, err = panelTextParam(params, "confirmLabel", false, 80, false); err != nil {
			return nil, err
		}
		if req.CancelLabel, err = panelTextParam(params, "cancelLabel", false, 80, false); err != nil {
			return nil, err
		}
		if rawDanger, ok := params["danger"]; ok && rawDanger != nil {
			danger, ok := rawDanger.(bool)
			if !ok {
				return nil, errors.New("invalid danger")
			}
			req.Danger = danger
		}
		return req, nil
	case "ui.copy":
		if err := mgr.Broker().Authorize(pluginID, spec.Permission); err != nil {
			return nil, err
		}
		if _, ok := params["text"]; !ok {
			return nil, errors.New("text is required")
		}
		text, err := panelTextParam(params, "text", false, 1<<20, true)
		if err != nil {
			return nil, err
		}
		return panelCopyRequest{Text: text}, nil
	case "ui.openExternal":
		if err := mgr.Broker().Authorize(pluginID, spec.Permission); err != nil {
			return nil, err
		}
		rawURL, err := panelTextParam(params, "url", true, 2048, false)
		if err != nil {
			return nil, err
		}
		if err := a.OpenURL(rawURL); err != nil {
			return nil, err
		}
		mgr.Broker().Audit(pluginID, "PANEL_UI", method)
		return map[string]any{"ok": true}, nil
	case "storage.get", "storage.set", "storage.list", "storage.delete":
		if err := mgr.Broker().Authorize(pluginID, spec.Permission); err != nil {
			return nil, err
		}
		if method == "storage.list" {
			keys, err := mgr.ViewStorageList(pluginID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"keys": keys}, nil
		}
		key, err := panelTextParam(params, "key", true, 128, false)
		if err != nil {
			return nil, err
		}
		switch method {
		case "storage.get":
			value, found, err := mgr.ViewStorageGet(pluginID, key)
			if err != nil {
				return nil, err
			}
			return map[string]any{"value": value, "found": found}, nil
		case "storage.set":
			if err := mgr.ViewStorageSet(pluginID, key, params["value"]); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true}, nil
		case "storage.delete":
			deleted, err := mgr.ViewStorageDelete(pluginID, key)
			if err != nil {
				return nil, err
			}
			return map[string]any{"deleted": deleted}, nil
		}
	case "ui.showForm", "ui.setTitle", "ui.setBadge", "ui.openView", "ui.close", "ui.navigate":
		return panelUICall(mgr, pluginID, method, params)
	case "vm.get":
		return a.panelVMGet(mgr, pluginID, params)
	case "settings.get", "settings.set":
		return a.panelSettingsCall(mgr, pluginID, method, params)
	case "file.pick", "file.save", "file.read", "file.write":
		return a.panelFileCall(mgr, pluginID, method, params)
	case "task.start", "task.update", "task.finish":
		return a.panelTaskCall(mgr, pluginID, method, params)
	case "net.fetch":
		return panelNetFetch(mgr, pluginID, params)
	case "events.subscribe", "events.unsubscribe":
		return panelEventsCall(mgr, pluginID, method, params)
	default:
		return nil, fmt.Errorf("panel bridge method %q is not allowed", method)
	}
	return nil, fmt.Errorf("panel bridge method %q is not allowed", method)
}
