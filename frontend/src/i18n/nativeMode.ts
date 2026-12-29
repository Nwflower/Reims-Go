import type { Locale } from '../types'
import { locText } from './index'

const launch = {
  'zh-CN': '以原生模式启动',
  'en-US': 'Launch in Native Mode',
}

export function nativeModeLabel(locale: Locale): string {
  return locText(launch, locale)
}
