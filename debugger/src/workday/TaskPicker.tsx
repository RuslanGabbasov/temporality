import { useEffect, useState } from 'react'
import { workTasks, type WorkTask } from '../kernelApi'
import { useT } from '../i18n'
import { OPEN_STATUSES } from './helpers'
import { inputStyle } from './styles'

// Small «pick an open task» select used by the inbox merge action and the
// dependency editor. One fetch per mount — the pool is the caller's open
// work (scope=mine), capped at 50 rows.

export default function TaskPicker({ value, onChange, excludeID, placeholder, style }: {
  value: string
  onChange: (taskID: string) => void
  excludeID?: string
  placeholder?: string
  style?: React.CSSProperties
}) {
  const t = useT()
  const [tasks, setTasks] = useState<WorkTask[]>([])

  useEffect(() => {
    let alive = true
    workTasks({ scope: 'mine', status: OPEN_STATUSES.join(','), limit: 50 })
      .then((page) => { if (alive) setTasks(page.tasks ?? []) })
      .catch(() => {})
    return () => { alive = false }
  }, [])

  return (
    <select value={value} onChange={(e) => onChange(e.target.value)} style={{ ...inputStyle, ...style }}>
      <option value="">{placeholder ?? t('workday.picker_ph')}</option>
      {tasks
        .filter((task) => task.id !== excludeID)
        .map((task) => (
          <option key={task.id} value={task.id}>{task.title || task.id}</option>
        ))}
    </select>
  )
}
