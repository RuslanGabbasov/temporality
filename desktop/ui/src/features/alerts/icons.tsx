/** Линейные SVG-иконки Alerts/Watch (§12–§13): компактные, currentColor. */

const stroke = {
  width: 15,
  height: 15,
  viewBox: "0 0 24 24",
  fill: "none",
  stroke: "currentColor",
  strokeWidth: 1.7,
  strokeLinecap: "round",
  strokeLinejoin: "round",
  "aria-hidden": true,
} as const;

/** Принять алерт к сведению (§12.6 acknowledge). */
export function CheckIcon() {
  return (
    <svg {...stroke}>
      <path d="M4 12.5l5 5L20 6.5" />
    </svg>
  );
}

/** Разрешить алерт (§12.6 resolve). */
export function CheckCircleIcon() {
  return (
    <svg {...stroke}>
      <circle cx="12" cy="12" r="9" />
      <path d="M8 12.5l2.7 2.7L16.5 9" />
    </svg>
  );
}

/** Меню реакций на алерт (§12.6). */
export function ReactIcon() {
  return (
    <svg {...stroke}>
      <path d="M13 2L4 14h7l-1 8 9-12h-7l1-8z" />
    </svg>
  );
}

/** Подписка Watch (§13.1). */
export function BellIcon() {
  return (
    <svg {...stroke}>
      <path d="M6 9a6 6 0 0 1 12 0c0 5 2 6 2 6H4s2-1 2-6z" />
      <path d="M10 20a2 2 0 0 0 4 0" />
    </svg>
  );
}

/** Создать подписку (§13.2). */
export function PlusIcon() {
  return (
    <svg {...stroke}>
      <path d="M12 5v14M5 12h14" />
    </svg>
  );
}

/** Изменить подписку (§13.2). */
export function PencilIcon() {
  return (
    <svg {...stroke}>
      <path d="M4 20h4l11-11-4-4L4 16v4z" />
      <path d="M13.5 6.5l4 4" />
    </svg>
  );
}

/** Удалить подписку (§13.2). */
export function TrashIcon() {
  return (
    <svg {...stroke}>
      <path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13" />
      <path d="M10 11v6M14 11v6" />
    </svg>
  );
}
