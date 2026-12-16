/** Линейные SVG-иконки Execution Control Plane: компактные, currentColor. */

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

/** Открыть Live View (§8.5). */
export function EyeIcon() {
  return (
    <svg {...stroke}>
      <path d="M2 12s3.5-6 10-6 10 6 10 6-3.5 6-10 6-10-6-10-6z" />
      <circle cx="12" cy="12" r="2.5" />
    </svg>
  );
}

/** Stop (§7.3–7.4). */
export function StopIcon() {
  return (
    <svg {...stroke}>
      <rect x="6" y="6" width="12" height="12" rx="2" />
    </svg>
  );
}

/** Отправить инструкцию (§10.4). */
export function SendIcon() {
  return (
    <svg {...stroke}>
      <path d="M21 3L10.5 13.5" />
      <path d="M21 3l-6.5 18-4-8-8-4L21 3z" />
    </svg>
  );
}

/** Диалог/Conversation (§8.5). */
export function ChatIcon() {
  return (
    <svg {...stroke}>
      <path d="M21 12a8 8 0 0 1-8 8H5l-2 2v-6a8 8 0 0 1 8-8h2a8 8 0 0 1 8 4z" />
    </svg>
  );
}

/** Экстренная остановка (§7.8/§9.5). */
export function EmergencyIcon() {
  return (
    <svg {...stroke}>
      <path d="M12 3l9 16H3l9-16z" />
      <path d="M12 9v5M12 16.5h.01" />
    </svg>
  );
}

/** Пауза (§7.1). */
export function PauseIcon() {
  return (
    <svg {...stroke}>
      <path d="M9 5v14M15 5v14" />
    </svg>
  );
}

/** Продолжить (§7.2). */
export function PlayIcon() {
  return (
    <svg {...stroke}>
      <path d="M7 5l12 7-12 7V5z" />
    </svg>
  );
}

/** Обновление списка. */
export function RefreshIcon() {
  return (
    <svg {...stroke}>
      <path d="M20 12a8 8 0 1 1-2.3-5.6" />
      <path d="M20 3v5h-5" />
    </svg>
  );
}

/** Терминальный вывод (§5.5). */
export function TerminalIcon() {
  return (
    <svg {...stroke}>
      <rect x="3" y="4" width="18" height="16" rx="2" />
      <path d="M7 9l3 3-3 3M13 15h4" />
    </svg>
  );
}

/** Изменения файлов (§5.4). */
export function FileIcon() {
  return (
    <svg {...stroke}>
      <path d="M6 2h8l4 4v16H6V2z" />
      <path d="M14 2v5h5M9 12h6M9 16h6" />
    </svg>
  );
}

/** Процессы (§5.4). */
export function ProcessIcon() {
  return (
    <svg {...stroke}>
      <rect x="4" y="4" width="16" height="16" rx="2" />
      <path d="M8 9h8M8 12h8M8 15h5" />
    </svg>
  );
}

/** Сеть (§5.4). */
export function NetworkIcon() {
  return (
    <svg {...stroke}>
      <circle cx="12" cy="12" r="9" />
      <path d="M3 12h18M12 3c2.5 2.6 2.5 15.4 0 18M12 3c-2.5 2.6-2.5 15.4 0 18" />
    </svg>
  );
}

/** Мандат (§3.4). */
export function ShieldIcon() {
  return (
    <svg {...stroke}>
      <path d="M12 3l8 3v6c0 4.5-3.2 7.8-8 9-4.8-1.2-8-4.5-8-9V6l8-3z" />
      <path d="M9 12l2 2 4-4" />
    </svg>
  );
}

/** Вмешательство (§3.8). */
export function InterventionIcon() {
  return (
    <svg {...stroke}>
      <path d="M12 3v6M12 15v6M3 12h6M15 12h6" />
      <circle cx="12" cy="12" r="3" />
    </svg>
  );
}

/** Среда исполнения (§3.2). */
export function TargetIcon() {
  return (
    <svg {...stroke}>
      <rect x="3" y="4" width="18" height="12" rx="2" />
      <path d="M8 20h8M12 16v4" />
    </svg>
  );
}

/** Список мандатов (§8.5 «Open active Mandates»). */
export function KeyIcon() {
  return (
    <svg {...stroke}>
      <circle cx="8" cy="15" r="4" />
      <path d="M11 12l9-9M17 6l3 3M14 9l3 3" />
    </svg>
  );
}
