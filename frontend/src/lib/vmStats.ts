import { useEffect, useState } from 'react'
import { VMStats } from '../types'
import { latestVMStats, subscribeVMStats } from './vmStatsPoller'

export { latestVMStats, refreshSubscribedVMStats, refreshVMStats } from './vmStatsPoller'

/** Live stats for one VM; `running` picks the sampling rate. Null name: none. */
export function useVMStats(driverID: string, name: string | null, running: boolean): VMStats | null {
  const [stats, setStats] = useState<VMStats | null>(() => latestVMStats(driverID, name))
  useEffect(() => {
    if (!name) { setStats(null); return }
    setStats(latestVMStats(driverID, name))
    return subscribeVMStats(driverID, name, running, setStats)
  }, [driverID, name, running])
  return stats
}
