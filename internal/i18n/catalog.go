package i18n

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/locales"
)

var (
	catalogOnce sync.Once
	catalog     map[Locale]map[string]string
	paramOrder  map[string][]string
)

var builtinGoDomains = []string{"native", "macos-glossary", "core"}

func ensureCatalog() {
	catalogOnce.Do(func() {
		zh := make(map[string]string, 960)
		en := make(map[string]string, 960)
		params := make(map[string][]string, 256)

		loadDomain := func(locDir string, dst map[string]string, recordParams bool) {
			for _, dom := range builtinGoDomains {
				raw, err := locales.FS.ReadFile(locDir + "/" + dom + ".json")
				if err != nil {
					continue
				}
				var entries map[string]json.RawMessage
				if err := json.Unmarshal(raw, &entries); err != nil {
					continue
				}
				for k, v := range entries {
					if strings.HasPrefix(k, "$") {
						continue
					}
					var plain string
					if err := json.Unmarshal(v, &plain); err == nil {
						dst[k] = plain
						if recordParams && strings.IndexByte(plain, '{') >= 0 {
							if _, exists := params[k]; !exists {
								if _, vars, err := ParseICU(plain); err == nil && len(vars) > 0 {
									params[k] = vars
								}
							}
						}
						continue
					}
					var meta struct {
						Message string   `json:"message"`
						Params  []string `json:"$params"`
					}
					if err := json.Unmarshal(v, &meta); err != nil {
						continue
					}
					dst[k] = meta.Message
					if recordParams {
						if len(meta.Params) > 0 {
							params[k] = meta.Params
						} else if strings.IndexByte(meta.Message, '{') >= 0 {
							if _, exists := params[k]; !exists {
								if _, vars, err := ParseICU(meta.Message); err == nil && len(vars) > 0 {
									params[k] = vars
								}
							}
						}
					}
				}
			}
		}

		// Load zh-CN first (recording declared $params), then en-US (filling any
		// $params declared only on en-US or inferred from placeholders).
		loadDomain("zh-CN", zh, true)
		loadDomain("en-US", en, true)

		catalog = map[Locale]map[string]string{
			ZhCN: zh,
			EnUS: en,
		}
		paramOrder = params
	})
}
