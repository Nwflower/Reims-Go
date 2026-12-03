import type { HostReport } from '../types'

export function nestedVirtAvailable(host: HostReport): boolean {
  const caps = host.whpx_caps
  return host.whpx === 'ready' && !host.needs_cold_reboot_workaround &&
    !!caps?.nested_virt_property && !!caps.kernel_irqchip_available &&
    (!!caps.nested_vmx || (!!caps.nested_svm && !!caps.nested_npt))
}
