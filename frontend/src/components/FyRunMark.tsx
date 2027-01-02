import React from 'react'

/** The FyRun engine's mark, from docs/assets/fyrun-mark.svg in the FyRun repository. */
export const FyRunMark: React.FC<{ size: number }> = ({ size }) => (
  <svg width={size} height={size} viewBox="8 8 104 104" aria-hidden="true">
    <path fill="#183db9" d="M12 32L14 30H34L44 40L24 60L12 48Z" />
    <path fill="#2462f5" d="M12 80L22 70H46L48 72L12 108Z" />
    <path fill="#3678ff" d="M12 32L32 12H108L88 32H12Z" />
    <path fill="#10c5ce" d="M20 72L40 52H88L68 72Z" />
  </svg>
)
