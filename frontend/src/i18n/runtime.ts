import { coreEn, coreZh } from './domains/core.gen'
import { pluginsEn, pluginsZh } from './domains/plugins.gen'
import { settingsEn, settingsZh } from './domains/settings.gen'
import { vmEn, vmZh } from './domains/vm.gen'
import { wizardEn, wizardZh } from './domains/wizard.gen'

export const builtinDict: Record<'zh-CN' | 'en-US', Record<string, string>> = {
  'zh-CN': { ...coreZh, ...vmZh, ...wizardZh, ...settingsZh, ...pluginsZh },
  'en-US': { ...coreEn, ...vmEn, ...wizardEn, ...settingsEn, ...pluginsEn },
}

export function registerBuiltinDomain(zh: Record<string, string>, en: Record<string, string>): void {
  Object.assign(builtinDict['zh-CN'], zh)
  Object.assign(builtinDict['en-US'], en)
}
