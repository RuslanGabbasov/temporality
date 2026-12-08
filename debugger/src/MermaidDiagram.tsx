import { useEffect, useId, useRef, useState } from 'react'
import { normalizeErDiagram, readableOnFill, repairFlowchartIds } from '@temporality/ui-core'

// Общая логика восстановления диаграмм живёт в @temporality/ui-core;
// реэкспорт держит прежние имена модуля для потребителей и тестов.
export { normalizeErDiagram, readableOnFill, repairFlowchartIds }



/** Mermaid theme bridge: `theme: 'base'` accepts full themeVariables, so the
 *  diagram is painted from the app's `--tm-*` tokens (read at render time via
 *  getComputedStyle) instead of mermaid's fixed `neutral` palette — nodes,
 *  clusters, edges and labels stay readable in both themes and match the
 *  hand-rolled presentation charts. `darkMode` follows the `data-theme`
 *  attribute theme.tsx writes on <html>. */
export function mermaidTheme(): { darkMode: boolean; themeVariables: Record<string, string> } {
  const styles = getComputedStyle(document.documentElement)
  const token = (name: string, fallback: string) => styles.getPropertyValue(name).trim() || fallback
  const darkMode = document.documentElement.getAttribute('data-theme') !== 'light'
  const background = token('--tm-bg', darkMode ? '#0F1F1D' : '#F7F5F0')
  const elevated = token('--tm-elevated', background)
  const raised = token('--tm-raised', elevated)
  const border = token('--tm-border', darkMode ? 'rgba(237,232,223,0.10)' : 'rgba(15,31,29,0.12)')
  const borderStrong = token('--tm-border-strong', border)
  const text = token('--tm-text', darkMode ? '#EDE8DF' : '#0F1F1D')
  const text2 = token('--tm-text-2', text)
  const text3 = token('--tm-text-3', text2)
  const teal = token('--tm-teal', '#2A6B63')
  const chart = (n: number) => token(`--tm-chart-${n}`, teal)
  // Mindmap (and git-graph) paint branches, node fills and labels from the
  // cScale/git ramp — mermaid's defaults there are the dark git palette, the
  // «страшно чёрные» mindmaps. The brand ramp gives every branch its chart
  // color (xmind-like), and the label color is picked for contrast on the
  // fill — the yellow band gets dark text, the blue band white.
  const ramp: Record<string, string> = {}
  // mermaid paints section styles only for -1..THEME_COLOR_LIMIT-2, while
  // assignSections numbers the root branches d%11 (0..10): the ramp must
  // cover all eleven, or the 8th+ branch gets no fill rule at all — its box
  // then inherits fill:currentColor from the svg (the canvas text color) and
  // the label inherits it too: cream text on a cream box, invisible.
  for (let n = 1; n <= 11; n++) {
    const fill = chart(((n - 1) % 6) + 1)
    ramp[`cScale${n}`] = fill
    ramp[`cScaleInv${n}`] = fill
    // Dark theme: the label sits ON the vivid band, so pick per fill — the
    // yellow band takes dark text. Light theme: keep the canvas text color
    // (the «invisible text in the light theme» regression: light labels on
    // light boxes).
    ramp[`cScaleLabel${n}`] = darkMode ? readableOnFill(fill) : text
  }
  ramp.cScale0 = teal
  ramp.cScaleInv0 = teal
  ramp.cScaleLabel0 = readableOnFill(teal)
  return {
    darkMode,
    themeVariables: {
      background,
      fontFamily: token('--tm-font', styles.fontFamily || 'sans-serif'),
      // Node fill / text / border from the surface hierarchy.
      primaryColor: elevated,
      primaryTextColor: text,
      primaryBorderColor: borderStrong,
      secondaryColor: raised,
      secondaryTextColor: text,
      tertiaryColor: background,
      tertiaryTextColor: text2,
      mainBkg: elevated,
      nodeBorder: borderStrong,
      clusterBkg: background,
      clusterBorder: border,
      titleColor: text,
      textColor: text,
      // Edges need more contrast than a hairline border: the teal reads on
      // light backgrounds, the muted text tone on dark ones.
      lineColor: darkMode ? text3 : teal,
      edgeLabelBackground: background,
      noteBkgColor: raised,
      noteTextColor: text,
      noteBorderColor: border,
      // Categorical fills for pie/donut diagrams match ChartView's palette.
      pie1: chart(1), pie2: chart(2), pie3: chart(3), pie4: chart(4), pie5: chart(5), pie6: chart(6),
      pie7: chart(1), pie8: chart(2),
      pieTitleTextColor: text,
      pieLegendTextColor: text2,
      pieSectionTextColor: background,
      pieOuterStrokeColor: border,
      pieStrokeColor: background,
      // ER attribute rows: mermaid derives their fill from primaryColor and
      // lands on light pastels that clash with the theme text («white on
      // light» inside entity boxes). Explicit subtle tints keep the
      // attribute text readable in both themes. The legacy stylesheet vars
      // below are NOT enough: the neo-look renderer paints rows from
      // rowEven/rowOdd, and the base theme derives rowOdd as
      // lighten(primaryColor, 75) — in the dark theme a near-white pastel on
      // the brand hue, i.e. cream text on a light-blue band («white on
      // light-blue» incident). Translucent tints keep both row stripes inside
      // the surface hierarchy; the divider lines carry the structure.
      attributeBackgroundColorEven: darkMode ? 'rgba(255,255,255,0.05)' : 'rgba(15,31,29,0.05)',
      attributeBackgroundColorOdd: darkMode ? 'rgba(255,255,255,0.10)' : 'rgba(15,31,29,0.09)',
      rowEven: darkMode ? 'rgba(255,255,255,0.05)' : 'rgba(15,31,29,0.05)',
      rowOdd: darkMode ? 'rgba(255,255,255,0.10)' : 'rgba(15,31,29,0.09)',
      // Branch palette for mindmap/git-graph (see the ramp above).
      git0: teal,
      gitBranchLabel0: readableOnFill(teal),
      // mermaid's default 12: sections -1..10, exactly the d%11 branch
      // numbering. Anything shorter silently unstyles the trailing branches.
      THEME_COLOR_LIMIT: '12',
      ...ramp,
    },
  }
}



/** Renders one ```mermaid fenced block as an SVG diagram.
 *
 *  the mermaid bundle (~1 MB) is loaded lazily on the first diagram — pages
 *  without diagrams never pay for it. Rendering failures (a malformed chart
 *  from a model) degrade to the chart source in a <pre>, never break the
 *  artifact. Charts are parse-checked BEFORE render: a failing render paints
 *  mermaid's giant error bomb into the document even though it also throws.
 *  A chart failing on a reserved word used as a node id (`graph`, `end`,
 *  `style`…) gets one repair attempt (repairFlowchartIds) before degrading.
 *  mermaid's own securityLevel stays 'strict': diagram labels are
 *  model-generated text and must not execute. */
export default function MermaidDiagram({ chart }: { chart: string }) {
  const t = { error: 'Diagram failed to render — showing the source' }
  const [svg, setSvg] = useState('')
  const [failed, setFailed] = useState(false)
  // The renderer throws bare strings/Errors with no context; surfacing them
  // turns a «failed to render» report into an actionable diagnostic (parse
  // rejections have no message — the plain notice covers those).
  const [errorText, setErrorText] = useState('')
  // Theme toggles rewrite attributes on <html> (theme.tsx writes data-theme);
  // watching them bumps this counter so the render effect below re-runs with
  // freshly computed themeVariables.
  const [themeTick, setThemeTick] = useState(0)
  const id = useId().replace(/[^a-zA-Z0-9]/g, '')
  const rendered = useRef('')

  useEffect(() => {
    const observer = new MutationObserver(() => setThemeTick((tick) => tick + 1))
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme', 'class'] })
    return () => observer.disconnect()
  }, [])

  useEffect(() => {
    let cancelled = false
    let key = ''
    ;(async () => {
      try {
        const mermaid = (await import('mermaid')).default
        const { darkMode, themeVariables } = mermaidTheme()
        mermaid.initialize({ startOnLoad: false, securityLevel: 'strict', theme: 'base', darkMode, themeVariables, suppressErrorRendering: true })
        let candidate = normalizeErDiagram(chart)
        let parse = await mermaid.parse(candidate, { suppressErrors: true })
        if (parse === false) {
          // Second chance: the model named a node after a word the flowchart
          // lexer reserves (graph, end, style…). Rename those ids and retry —
          // only charts that ALREADY failed reach this branch, so a valid
          // chart is never rewritten.
          const repaired = normalizeErDiagram(repairFlowchartIds(chart))
          if (repaired !== candidate) {
            candidate = repaired
            parse = await mermaid.parse(candidate, { suppressErrors: true })
          }
        }
        if (cancelled) return
        if (parse === false) { setFailed(true); return }
        key = `mermaid-${id}-${themeTick}-${candidate.length}`
        const { svg: renderedSvg } = await mermaid.render(key, candidate)
        if (cancelled) return
        rendered.current = chart
        setSvg(renderedSvg)
      } catch (err) {
        // Belt and braces: remove any error container mermaid left behind.
        if (key) { document.getElementById(`d${key}`)?.remove(); document.getElementById(key)?.remove() }
        if (!cancelled) {
          setErrorText(err instanceof Error ? err.message : typeof err === 'string' ? err : '')
          setFailed(true)
        }
      }
    })()
    return () => { cancelled = true }
  }, [chart, id, themeTick])

  if (failed) {
    return (
      <div>
        <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)', marginBottom: '0.15rem' }}>{t.error}</div>
        {errorText ? <div style={{ fontSize: '0.66rem', color: 'var(--tm-text-3)', marginBottom: '0.15rem', fontFamily: '"SFMono-Regular", Consolas, monospace' }}>{errorText}</div> : null}
        <pre title={errorText || undefined} style={{ padding: '0.5rem', background: 'var(--tm-raised)', color: 'var(--tm-text-2)', fontSize: '0.72rem', fontFamily: '"SFMono-Regular", Consolas, monospace', maxHeight: '260px', overflow: 'auto', borderRadius: '4px', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{chart}</pre>
      </div>
    )
  }

  return (
    <div
      className="mermaid-diagram"
      data-chart={rendered.current ? undefined : 'pending'}
      // mermaid.render produces a self-contained SVG; securityLevel 'strict'
      // strips scripts and event handlers from model-generated labels.
      dangerouslySetInnerHTML={{ __html: svg }}
    />
  )
}
