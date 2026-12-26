import { LoaderCircle } from 'lucide-react'
import React from 'react'
import { taskDetail } from '../lib/tasks'
import type { Task } from '../types'

interface Props {
  task: Task
  as?: 'div' | 'span'
  iconSize?: number
}

export const TaskProgressInline: React.FC<Props> = ({ task, as = 'div', iconSize = 14 }) => {
  const Tag = as
  return (
    <Tag className="row-sub task-inline">
      <LoaderCircle size={iconSize} className="spin" aria-hidden="true" />
      {task.percent >= 0 && (
        <span className="progress rg-p-progress" aria-hidden="true">
          <span className="progress-fill" style={{ transform: `scaleX(${Math.max(0, Math.min(1, task.percent / 100))})` }} />
        </span>
      )}
      <span>{task.percent >= 0 ? `${Math.floor(task.percent)}%` : ''} {taskDetail(task)}</span>
    </Tag>
  )
}
