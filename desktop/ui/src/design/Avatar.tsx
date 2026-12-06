import { cx } from "./cx";

export interface AvatarProps {
  name: string;
  src?: string;
  size?: "sm" | "md" | "lg";
  className?: string;
  title?: string;
}

/** Инициалы из имени: «Ada Lovelace» → «AL». */
export function initials(name: string): string {
  const words = name.trim().split(/\s+/).filter((w) => w.length > 0);
  if (words.length === 0) return "?";
  const first = words[0][0] ?? "";
  const last = words.length > 1 ? words[words.length - 1][0] ?? "" : "";
  return (first + last).toUpperCase() || "?";
}

export function Avatar({ name, src, size = "md", className, title }: AvatarProps) {
  return (
    <span
      className={cx("avatar", `avatar--${size}`, className)}
      title={title ?? name}
      role="img"
      aria-label={name}
    >
      {src ? <img className="avatar-img" src={src} alt="" /> : <span aria-hidden="true">{initials(name)}</span>}
    </span>
  );
}
