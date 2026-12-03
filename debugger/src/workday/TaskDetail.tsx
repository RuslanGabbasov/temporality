import type { WorkTask } from '../kernelApi'
import TaskForm from './TaskForm'

// TaskDetail is the edit-mode face of TaskForm — the one task card shared by
// creation and editing («не мешанина из контролов»): the name stays because
// TaskCard mounts it and the tests pin its root testid. All the editing logic
// (draft → one save, live participants, dependencies, history) lives in
// TaskForm next to the create mode.

export default function TaskDetail({ task, projects, defaultProjectID, onUpdated, onDeleted, onClose }: {
  task: WorkTask
  projects: { id: string; name: string }[]
  /** The list's project filter — a task without a project inherits it. */
  defaultProjectID?: string
  onUpdated: (task: WorkTask) => void
  onDeleted: (id: string) => void
  /** Collapses the card (the list is not a scroll box while a card is open). */
  onClose?: () => void
}) {
  return (
    <TaskForm
      mode="edit"
      task={task}
      projects={projects}
      defaultProjectID={defaultProjectID}
      onSaved={onUpdated}
      onDeleted={onDeleted}
      onClose={onClose}
    />
  )
}
