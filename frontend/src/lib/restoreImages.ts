import type { CachedInstaller, Release } from '../types'

interface RestoreImageChoice {
  version: string
  build: string
  label: string
  key: string
}

/** Offer the catalog release and all finished restore images for local reuse. */
export function restoreImageChoices(release: Release | undefined, cached: CachedInstaller[]): RestoreImageChoice[] {
  const choices = new Map<string, RestoreImageChoice>()
  const add = (title: string, version: string, build: string) => {
    const key = restoreImageChoiceKey(version, build)
    if (choices.has(key)) return
    const label = title.includes(version) ? title : `${title} ${version}`
    choices.set(key, { key, version, build, label: build ? `${label} (${build})` : label })
  }
  if (release) add(release.title, release.version, release.build)
  for (const image of cached) {
    if (image.kind !== 'ipsw' || image.partial || !image.path || !image.version) continue
    add(image.title || 'macOS', image.version, image.build ?? '')
  }
  return [...choices.values()]
}

export function restoreImageChoiceKey(version: string, build: string): string {
  return `${version}|${build}`
}

export function matchesRestoreImage(image: CachedInstaller, version: string, build: string): boolean {
  return image.kind === 'ipsw' && image.version === version && (image.build ?? '') === build
}

export function cachedRestoreImage(cached: CachedInstaller[], version: string, build: string): CachedInstaller | undefined {
  return cached.find((image) => !image.partial && !!image.path && matchesRestoreImage(image, version, build))
}

export function restoreImagePathMissing(cached: CachedInstaller[], version: string, build: string): boolean {
  return cached.some((image) => !image.partial && !image.path && matchesRestoreImage(image, version, build))
}

/** First complete restore image in the installer cache, regardless of its build. */
export function cachedARMImage(cached: CachedInstaller[] | null | undefined): CachedInstaller | undefined {
  return (cached ?? []).find((image) => image.kind === 'ipsw' && !image.partial && !!image.path)
}
