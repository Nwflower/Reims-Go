import { useEffect, useRef, useState } from 'react'
import { OnFileDrop, OnFileDropOff } from '../wails'

/**
 * Native Wails file drag-and-drop. Returns whether files are being dragged
 * over the window while it accepts them.
 */
export function useFileDrop(accepts: boolean, onDrop: (paths: string[]) => void): boolean {
  const [dropping, setDropping] = useState(false)
  const latest = useRef({ accepts, onDrop })
  latest.current = { accepts, onDrop }

  useEffect(() => {
    let depth = 0
    const onEnter = (e: DragEvent) => {
      if (!latest.current.accepts) return
      if (e.dataTransfer?.types?.includes('Files')) { depth++; setDropping(true) }
    }
    const onLeave = () => {
      depth = Math.max(0, depth - 1)
      if (depth === 0) setDropping(false)
    }
    const onEnd = () => { depth = 0; setDropping(false) }
    window.addEventListener('dragenter', onEnter)
    window.addEventListener('dragleave', onLeave)
    window.addEventListener('drop', onEnd)
    OnFileDrop((_x, _y, paths) => {
      onEnd()
      if (latest.current.accepts && paths?.length) latest.current.onDrop(paths)
    }, true)
    return () => {
      window.removeEventListener('dragenter', onEnter)
      window.removeEventListener('dragleave', onLeave)
      window.removeEventListener('drop', onEnd)
      OnFileDropOff()
    }
  }, [])

  return dropping
}
