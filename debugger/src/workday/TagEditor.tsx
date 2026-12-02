import { useCallback, useRef, useState } from 'react'
import { workspaceApi } from '../workspaceApi'
import { workTaskTags, type WorkTag } from '../kernelApi'
import { mergeTagCatalogs } from './helpers'
import SuggestChips from '../SuggestChips'

// Метки задач (ТЗ §7.1): the artifact-style tag editor — chips + input with
// suggestions merged from the task catalog (GET /v1/dashboard/tasks/tags) and
// the artifact catalog (workspaceApi.artifactTags), deduped, most-used first.
// Saving goes through the caller's task PATCH (tags array; the backend
// normalizes).

/** The merged suggestion catalog — one fetch per call, best-effort. */
export async function loadTagCatalog(): Promise<WorkTag[]> {
  const [taskTags, artifactTags] = await Promise.all([
    workTaskTags().catch(() => ({ tags: [] })),
    workspaceApi.artifactTags().catch(() => ({ tags: [] })),
  ])
  return mergeTagCatalogs(taskTags.tags, artifactTags.tags)
}

export default function TagEditor({ id, value, onCommit, busy, placeholder, style }: {
  id?: string
  value: string[]
  onCommit: (tags: string[]) => void
  busy?: boolean
  placeholder?: string
  style?: React.CSSProperties
}) {
  const [options, setOptions] = useState<WorkTag[]>([])
  const loadedRef = useRef(false)

  // The catalog is a lazy hint: only fetched when the user reaches for it.
  const ensureOptions = useCallback(() => {
    if (loadedRef.current) return
    loadedRef.current = true
    loadTagCatalog()
      .then((tags) => setOptions(tags))
      .catch(() => {})
  }, [])

  return (
    <div style={style} onFocusCapture={ensureOptions} onMouseDownCapture={ensureOptions}>
      <SuggestChips
        id={id ?? 'task-tags'}
        value={value}
        onChange={(next) => { if (!busy) onCommit(next) }}
        suggestions={options.map((o) => o.tag)}
        placeholder={placeholder}
      />
    </div>
  )
}
