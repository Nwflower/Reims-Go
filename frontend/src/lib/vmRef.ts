export interface VMRefLike {
  name: string
  driver_id?: string
}

/** Matches driver.VMRef.Key while tolerating pre-VMRef test/host snapshots. */
export function vmRefKey(vm: VMRefLike): string {
  return vm.driver_id ? `${vm.driver_id}:${vm.name}` : vm.name
}
