package runtime

import (
	"slices"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// LocalizeKindSpecs returns a copy of items with active Language Pack
// pluginOverrides applied to each runtime kind's display name.
func LocalizeKindSpecs(overrides plugin.LocaleOverrides, items []rt.KindSpec) []rt.KindSpec {
	if len(items) == 0 {
		return items
	}
	out := slices.Clone(items)
	reg := overrides.Registry()
	for i := range out {
		ks := &out[i]
		if !ks.Name.HasAny() && (ks.NameZh != "" || ks.NameEn != "") {
			ks.Name = i18n.LocalizedText{ZhCN: ks.NameZh, EnUS: ks.NameEn}
		}
		if ks.Builtin && ks.PluginID != builtin.IDCore {
			ks.Name = overrides.LocalizePluginField(builtin.IDCore, ks.Name, "runtimeKind."+ks.Kind+".name")
		}
		if ks.PluginID != "" {
			if reg != nil {
				if _, hasPlugin := reg.ManifestOf(ks.PluginID); !hasPlugin {
					ks.Name = overrides.LocalizePluginName(ks.PluginID, ks.Name, "runtimeKind."+ks.Kind+".name", "runtimeKind.name")
				} else {
					ks.Name = overrides.LocalizePluginField(ks.PluginID, ks.Name, "runtimeKind."+ks.Kind+".name", "runtimeKind.name")
				}
			} else {
				ks.Name = overrides.LocalizePluginField(ks.PluginID, ks.Name, "runtimeKind."+ks.Kind+".name", "runtimeKind.name")
			}
		}
		if ks.Name.ZhCN != "" {
			ks.NameZh = ks.Name.ZhCN
		}
		if ks.Name.EnUS != "" {
			ks.NameEn = ks.Name.EnUS
		}
	}
	return out
}
