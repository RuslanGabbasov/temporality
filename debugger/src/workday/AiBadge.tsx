import type { ReactNode } from 'react'
import { Ai, Information } from '@carbon/icons-react'
import { useT } from '../i18n'
import type { AiConfidence, AiSource } from './types'

// AI visual language (docs/personal-work-os.md §12.4): any value the
// supervisor suggested is unmistakably marked as a suggestion, provenance
// from sources is marked as such, and user-entered facts render plain.
// The tooltip (title) carries confidence + justification for model values.

export interface AiBadgeProps {
  source: AiSource | string
  confidence?: AiConfidence | string
  justification?: string
  children: ReactNode
}

export function sourceLabelKey(source: string): string {
  if (source === 'user') return 'workday.ai_fact'
  if (source === 'context') return 'workday.ai_context'
  return 'workday.ai_model'
}

export function confidenceLabelKey(confidence: string): string {
  if (confidence === 'high') return 'workday.ai_conf_high'
  if (confidence === 'low') return 'workday.ai_conf_low'
  return 'workday.ai_conf_medium'
}

export default function AiBadge({ source, confidence, justification, children }: AiBadgeProps) {
  const t = useT()
  const kind = source === 'user' ? 'user' : source === 'context' ? 'context' : 'model'
  const tipParts = [t(sourceLabelKey(kind))]
  if (kind === 'model') tipParts.push(t(confidenceLabelKey(confidence ?? 'medium')))
  if (justification) tipParts.push(justification)

  if (kind === 'user') {
    // A fact: plain text — the absence of the marker IS the marker.
    return <span data-ai="user" title={tipParts.join(' — ')}>{children}</span>
  }

  const ai = kind === 'model'
  return (
    <span
      data-ai={kind}
      data-confidence={ai ? (confidence ?? 'medium') : undefined}
      title={tipParts.join(' — ')}
      style={{
        display: 'inline-flex',
        alignItems: 'baseline',
        gap: '0.2rem',
        borderBottom: ai ? '1px dashed var(--tm-teal, #4fbdba)' : '1px dotted var(--tm-text-3)',
        cursor: 'help',
      }}
    >
      {ai
        ? <Ai size={12} style={{ color: 'var(--tm-teal, #4fbdba)', flexShrink: 0 }} aria-hidden />
        : <Information size={11} style={{ color: 'var(--tm-text-3)', flexShrink: 0 }} aria-hidden />}
      <span>{children}</span>
    </span>
  )
}

/** Compose the tooltip triple «вид — уверенность — обоснование» for a value
 *  whose provenance record is a proposal.fields[] row. */
export function fieldMetaOf(field: { source?: string; confidence?: string; justification?: string } | undefined): {
  source: AiSource | string
  confidence?: string
  justification?: string
} {
  return {
    source: field?.source ?? 'model',
    confidence: field?.confidence,
    justification: field?.justification,
  }
}
