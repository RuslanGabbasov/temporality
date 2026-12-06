import { useRef } from "react";
import type { ReactNode } from "react";

import { cx } from "./cx";
import { moveSelection, navKeyOf } from "./keyboard";

export interface TabDef {
  id: string;
  label: ReactNode;
  disabled?: boolean;
}

export interface TabsProps {
  tabs: TabDef[];
  active: string;
  onChange: (id: string) => void;
  className?: string;
  ariaLabel?: string;
}

/** Вкладки с roving-фокусом: ←/→/Home/End (§18.4). */
export function Tabs({ tabs, active, onChange, className, ariaLabel }: TabsProps) {
  const refs = useRef<Array<HTMLButtonElement | null>>([]);

  const focusTab = (index: number) => {
    const enabled = tabs.map((t, i) => ({ t, i })).filter((x) => !x.t.disabled);
    const target = enabled.find((x) => x.i === index) ?? enabled[0];
    if (target) refs.current[target.i]?.focus();
  };

  return (
    <div className={cx("tabs", className)} role="tablist" aria-label={ariaLabel}>
      {tabs.map((tab, i) => (
        <button
          key={tab.id}
          ref={(el) => {
            refs.current[i] = el;
          }}
          type="button"
          role="tab"
          id={`tab-${tab.id}`}
          aria-selected={active === tab.id}
          aria-controls={`tabpanel-${tab.id}`}
          tabIndex={active === tab.id ? 0 : -1}
          disabled={tab.disabled}
          className={cx("tab", active === tab.id && "tab--active")}
          onClick={() => onChange(tab.id)}
          onKeyDown={(e) => {
            const nav = navKeyOf(e.key);
            if (!nav || (nav !== "left" && nav !== "right" && nav !== "home" && nav !== "end")) return;
            e.preventDefault();
            const count = tabs.length;
            const next = moveSelection(i, count, nav, true);
            focusTab(next);
            const enabled = tabs[next] && !tabs[next].disabled ? next : i;
            if (tabs[enabled] && !tabs[enabled].disabled) onChange(tabs[enabled].id);
          }}
        >
          {tab.label}
        </button>
      ))}
    </div>
  );
}

export interface TabPanelProps {
  id: string;
  active: string;
  children: ReactNode;
  className?: string;
}

export function TabPanel({ id, active, children, className }: TabPanelProps) {
  if (active !== id) return null;
  return (
    <div role="tabpanel" id={`tabpanel-${id}`} aria-labelledby={`tab-${id}`} className={className}>
      {children}
    </div>
  );
}
