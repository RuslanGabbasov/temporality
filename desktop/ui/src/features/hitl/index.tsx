/**
 * Waiting for Me (§6.5) — &#1086;&#1076;&#1080;&#1085; &#1080;&#1079; &#1075;&#1083;&#1072;&#1074;&#1085;&#1099;&#1093; &#1101;&#1082;&#1088;&#1072;&#1085;&#1086;&#1074;: &#1074;&#1089;&#1077; &#1076;&#1077;&#1081;&#1089;&#1090;&#1074;&#1080;&#1103;, &#1090;&#1088;&#1077;&#1073;&#1091;&#1102;&#1097;&#1080;&#1077;
 * &#1091;&#1095;&#1072;&#1089;&#1090;&#1080;&#1103; &#1087;&#1086;&#1083;&#1100;&#1079;&#1086;&#1074;&#1072;&#1090;&#1077;&#1083;&#1103;. &#1043;&#1088;&#1091;&#1087;&#1087;&#1080;&#1088;&#1086;&#1074;&#1082;&#1072; &#1087;&#1086; &#1082;&#1088;&#1080;&#1090;&#1080;&#1095;&#1085;&#1086;&#1089;&#1090;&#1080;/&#1089;&#1088;&#1086;&#1082;&#1072;&#1084;, &#1092;&#1080;&#1083;&#1100;&#1090;&#1088;&#1099;, &#1088;&#1077;&#1096;&#1077;&#1085;&#1080;&#1103;
 * HITL (§8.3–8.5) &#1074;&#1089;&#1090;&#1088;&#1086;&#1077;&#1085;&#1099; &#1074; &#1088;&#1072;&#1073;&#1086;&#1095;&#1080;&#1081; &#1087;&#1086;&#1090;&#1086;&#1082;.
 */

import { useState } from "react";

import type { HITLDecisionKind } from "../../api/types";
import { Badge, Button, Card, EmptyState, Spinner, Toggle, cx, formatDue } from "../../design";
import { groupWaiting, countNeedsAction, type WaitingItem } from "./aggregate";
import { HitlRequestCard } from "./HitlRequestCard";
import type { DecisionDraft } from "./logic";
import { usePendingDecisionsCount, useWaitingState, waitingStore } from "./store";
import "./hitl.css";

const KIND_BADGES: Record<WaitingItem["kind"], { label: string; tone: "accent" | "info" | "warning" | "neutral" }> = {
  hitl: { label: "&#1056;&#1077;&#1096;&#1077;&#1085;&#1080;&#1077;", tone: "accent" },
  artifact_review: { label: "&#1057;&#1086;&#1075;&#1083;&#1072;&#1089;&#1086;&#1074;&#1072;&#1085;&#1080;&#1077;", tone: "info" },
  obligation: { label: "&#1054;&#1073;&#1103;&#1079;&#1072;&#1090;&#1077;&#1083;&#1100;&#1089;&#1090;&#1074;&#1086;", tone: "warning" },
  notice: { label: "&#1059;&#1074;&#1077;&#1076;&#1086;&#1084;&#1083;&#1077;&#1085;&#1080;&#1077;", tone: "neutral" },
};

function QuickActions({
  item,
  onDecide,
}: {
  item: WaitingItem;
  onDecide: (kind: HITLDecisionKind, draft: DecisionDraft) => void;
}) {
  if (item.kind === "artifact_review") {
    return (
      <span className="chip-row">
        <Button size="sm" variant="primary" onClick={() => onDecide("approve", {})}>
          &#1057;&#1086;&#1075;&#1083;&#1072;&#1089;&#1086;&#1074;&#1072;&#1090;&#1100;
        </Button>
        <Button size="sm" variant="danger" onClick={() => onDecide("reject", {})}>
          &#1054;&#1090;&#1082;&#1083;&#1086;&#1085;&#1080;&#1090;&#1100;
        </Button>
        <Button size="sm" variant="secondary" onClick={() => onDecide("request_changes", {})}>
          &#1053;&#1072; &#1076;&#1086;&#1088;&#1072;&#1073;&#1086;&#1090;&#1082;&#1091;
        </Button>
      </span>
    );
  }
  if (item.kind === "obligation") {
    return (
      <Button size="sm" variant="secondary" onClick={() => onDecide("approve", {})}>
        &#1054;&#1090;&#1084;&#1077;&#1090;&#1080;&#1090;&#1100; &#1074;&#1099;&#1087;&#1086;&#1083;&#1085;&#1077;&#1085;&#1085;&#1099;&#1084;
      </Button>
    );
  }
  if (item.kind === "notice") {
    return (
      <Button size="sm" variant="ghost" onClick={() => onDecide("approve", {})}>
        &#1055;&#1088;&#1086;&#1095;&#1080;&#1090;&#1072;&#1085;&#1086;
      </Button>
    );
  }
  return null;
}

export function WaitingForMeScreen() {
  const { loading, items, error } = useWaitingState();
  const pendingCount = usePendingDecisionsCount();
  const [onlyCritical, setOnlyCritical] = useState(false);
  const [showResolved, setShowResolved] = useState(false);

  const now = new Date();
  const filtered = items.filter((item) => {
    if (!showResolved && item.resolved) return false;
    if (onlyCritical && !item.critical) return false;
    return true;
  });
  const groups = groupWaiting(filtered, now);

  return (
    <div className="screen waiting-screen">
      <h1>Waiting for Me</h1>
      <p className="muted">
        &#1057;&#1086;&#1075;&#1083;&#1072;&#1089;&#1086;&#1074;&#1072;&#1085;&#1080;&#1103;, &#1088;&#1077;&#1096;&#1077;&#1085;&#1080;&#1103;, &#1079;&#1072;&#1087;&#1088;&#1086;&#1089;&#1099; &#1087;&#1086;&#1083;&#1085;&#1086;&#1084;&#1086;&#1095;&#1080;&#1081;, &#1091;&#1090;&#1086;&#1095;&#1085;&#1077;&#1085;&#1080;&#1103;, &#1089;&#1087;&#1086;&#1088;&#1085;&#1099;&#1077; &#1088;&#1077;&#1079;&#1091;&#1083;&#1100;&#1090;&#1072;&#1090;&#1099;,
        &#1082;&#1088;&#1080;&#1090;&#1080;&#1095;&#1077;&#1089;&#1082;&#1080;&#1077; &#1091;&#1074;&#1077;&#1076;&#1086;&#1084;&#1083;&#1077;&#1085;&#1080;&#1103; &#1080; &#1086;&#1073;&#1103;&#1079;&#1072;&#1090;&#1077;&#1083;&#1100;&#1089;&#1090;&#1074;&#1072; &#1073;&#1077;&#1079; &#1076;&#1074;&#1080;&#1078;&#1077;&#1085;&#1080;&#1103; (§6.5).
      </p>

      <div className="waiting-summary">
        <Badge tone="accent">&#1054;&#1078;&#1080;&#1076;&#1072;&#1102;&#1090; &#1091;&#1095;&#1072;&#1089;&#1090;&#1080;&#1103;: {pendingCount}</Badge>
        <Badge tone="warning">&#1042;&#1089;&#1077;&#1075;&#1086; &#1074; &#1089;&#1087;&#1080;&#1089;&#1082;&#1077;: {items.filter((i) => !i.resolved).length}</Badge>
        <Badge tone="danger">&#1050;&#1088;&#1080;&#1090;&#1080;&#1095;&#1085;&#1099;&#1093;: {items.filter((i) => i.critical && !i.resolved).length}</Badge>
        <span className="waiting-filters">
          <Toggle checked={onlyCritical} onChange={setOnlyCritical} label="&#1058;&#1086;&#1083;&#1100;&#1082;&#1086; &#1082;&#1088;&#1080;&#1090;&#1080;&#1095;&#1085;&#1099;&#1077;" />
          <Toggle checked={showResolved} onChange={setShowResolved} label="&#1055;&#1086;&#1082;&#1072;&#1079;&#1099;&#1074;&#1072;&#1090;&#1100; &#1088;&#1077;&#1096;&#1105;&#1085;&#1085;&#1099;&#1077;" />
        </span>
      </div>

      {error && <div className="error-banner">&#1054;&#1096;&#1080;&#1073;&#1082;&#1072; &#1079;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1080;: {error}</div>}
      {loading ? (
        <Spinner label="&#1047;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1072; Waiting for Me" />
      ) : filtered.length === 0 ? (
        <EmptyState
          title="&#1053;&#1080;&#1082;&#1072;&#1082;&#1080;&#1093; &#1076;&#1077;&#1081;&#1089;&#1090;&#1074;&#1080;&#1081; &#1085;&#1077; &#1090;&#1088;&#1077;&#1073;&#1091;&#1077;&#1090;&#1089;&#1103;"
          description="&#1042;&#1089;&#1077; &#1079;&#1072;&#1087;&#1088;&#1086;&#1089;&#1099; &#1086;&#1073;&#1088;&#1072;&#1073;&#1086;&#1090;&#1072;&#1085;&#1099;. &#1053;&#1086;&#1074;&#1099;&#1077; &#1087;&#1086;&#1103;&#1074;&#1103;&#1090;&#1089;&#1103; &#1079;&#1076;&#1077;&#1089;&#1100;, &#1082;&#1086;&#1075;&#1076;&#1072; &#1072;&#1075;&#1077;&#1085;&#1090;&#1099; &#1080;&#1083;&#1080; Supervisor &#1073;&#1091;&#1076;&#1091;&#1090; &#1078;&#1076;&#1072;&#1090;&#1100; &#1074;&#1072;&#1096;&#1077;&#1075;&#1086; &#1088;&#1077;&#1096;&#1077;&#1085;&#1080;&#1103;."
        />
      ) : (
        groups.map((group) => (
          <section key={group.key} className="waiting-group">
            <h2>
              {group.title} <span className="muted">({group.items.length})</span>
            </h2>
            {group.items.map((item) => (
              <div key={item.id} className={cx("waiting-item", item.resolved && "waiting-item--resolved")}>
                {item.kind === "hitl" && item.request ? (
                  <HitlRequestCard
                    item={item}
                    onDecide={(kind, draft) => void waitingStore.decide(item, kind, draft, "user")}
                    onDefer={(until) => void waitingStore.defer(item, until)}
                  />
                ) : (
                  <Card
                    title={item.title}
                    subtitle={
                      <span className="chip-row">
                        <Badge tone={KIND_BADGES[item.kind].tone}>{KIND_BADGES[item.kind].label}</Badge>
                        {item.critical && <Badge tone="danger">&#1082;&#1088;&#1080;&#1090;&#1080;&#1095;&#1085;&#1086;</Badge>}
                        {item.deadline && (
                          <Badge tone="neutral">&#1089;&#1088;&#1086;&#1082;: {formatDue(item.deadline, now)}</Badge>
                        )}
                        {item.resolved && <Badge tone="success">&#1074;&#1099;&#1087;&#1086;&#1083;&#1085;&#1077;&#1085;&#1086;</Badge>}
                      </span>
                    }
                    actions={
                      !item.resolved ? (
                        <QuickActions
                          item={item}
                          onDecide={(kind, draft) => void waitingStore.decide(item, kind, draft, "user")}
                        />
                      ) : undefined
                    }
                  >
                    {item.detail && <p className="muted">{item.detail}</p>}
                  </Card>
                )}
              </div>
            ))}
          </section>
        ))
      )}

      {!loading && filtered.length > 0 && (
        <p className="muted">
          &#1054;&#1090;&#1083;&#1086;&#1078;&#1077;&#1085;&#1085;&#1099;&#1077; &#1088;&#1077;&#1096;&#1077;&#1085;&#1080;&#1103; &#1074;&#1086;&#1079;&#1074;&#1088;&#1072;&#1097;&#1072;&#1102;&#1090;&#1089;&#1103; &#1074; &#1088;&#1072;&#1073;&#1086;&#1090;&#1091; &#1087;&#1086; &#1089;&#1088;&#1086;&#1082;&#1091;; &#1077;&#1075;&#1086; &#1080;&#1089;&#1090;&#1077;&#1095;&#1077;&#1085;&#1080;&#1077; &#1085;&#1077;
          &#1088;&#1072;&#1079;&#1088;&#1077;&#1096;&#1072;&#1077;&#1090; &#1079;&#1072;&#1087;&#1088;&#1086;&#1089; &#1072;&#1074;&#1090;&#1086;&#1084;&#1072;&#1090;&#1080;&#1095;&#1077;&#1089;&#1082;&#1080; (§8.5). &#1054;&#1078;&#1080;&#1076;&#1072;&#1102;&#1090; &#1088;&#1077;&#1096;&#1077;&#1085;&#1080;&#1103; &#1087;&#1088;&#1103;&#1084;&#1086; &#1089;&#1077;&#1081;&#1095;&#1072;&#1089;:{" "}
          {countNeedsAction(items)}.
        </p>
      )}
    </div>
  );
}

export { usePendingDecisionsCount };
export type { WaitingItem };
