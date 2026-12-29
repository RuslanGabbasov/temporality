/**
 * Design system: единый визуальный язык приложения (§18.4).
 * Все примитивы используют токены из `tokens.css`.
 */

import "./components.css";

export { Button } from "./Button";
export type { ButtonProps, ButtonSize, ButtonVariant } from "./Button";
export { Card } from "./Card";
export type { CardProps } from "./Card";
export { Badge } from "./Badge";
export type { BadgeProps, BadgeTone } from "./Badge";
export { Input } from "./Input";
export type { InputProps } from "./Input";
export { Toggle } from "./Toggle";
export type { ToggleProps } from "./Toggle";
export { Select } from "./Select";
export type { SelectOption, SelectProps } from "./Select";
export { Modal } from "./Modal";
export type { ModalProps } from "./Modal";
export { Tabs, TabPanel } from "./Tabs";
export type { TabDef, TabPanelProps, TabsProps } from "./Tabs";
export { EmptyState } from "./EmptyState";
export type { EmptyStateProps } from "./EmptyState";
export { Markdown } from "./Markdown";
export type { MarkdownProps } from "./Markdown";
export { parseStorageRef, formatStorageRef } from "./storageRef";
export type { StorageRef } from "./storageRef";
export { Avatar, initials } from "./Avatar";
export type { AvatarProps } from "./Avatar";
export { Icon, ICON_NAMES } from "./icons";
export type { IconName, IconProps } from "./icons";
export { Tooltip } from "./Tooltip";
export type { TooltipProps } from "./Tooltip";
export { Spinner, Skeleton } from "./Spinner";
export type { SkeletonProps, SpinnerProps } from "./Spinner";
export { List } from "./List";
export type { ListProps, ListRenderState } from "./List";
export { VirtualList } from "./VirtualList";
export type { VirtualListProps } from "./VirtualList";
export { useListKeyboard } from "./useListKeyboard";
export type { ListKeyboard, UseListKeyboardOptions } from "./useListKeyboard";
export { cx } from "./cx";
export { matchHotkey, moveSelection, navKeyOf, parseHotkey, isEditableTarget } from "./keyboard";
export type { HotkeyEventLike, HotkeyParts, NavKey } from "./keyboard";
export { computeWindow, scrollTopFor } from "./virtual";
export type { VirtualWindow } from "./virtual";
export {
  addDays,
  dayKey,
  formatDayLabel,
  formatDue,
  formatMinutes,
  formatPercent,
  formatPercentValue,
  formatTime,
  isOverdue,
  isSameDay,
  startOfDay,
} from "./format";
export {
  applyTheme,
  currentTheme,
  isThemeSetting,
  loadStoredTheme,
  resolveTheme,
  storeTheme,
  storedThemeRaw,
  systemPrefersDark,
} from "./theme";
export type { ResolvedTheme, ThemeSetting } from "./theme";
