// ── Cross-links inside rendered artifact bodies ────────────────────────────
// Three link kinds live in artifact markdown and must work in the read view:
// internal anchors («See [Setup](#setup)»), links to other artifacts
// («[Runbook](artifact:a1)») and @artifact:<id> mentions written by agents
// (the same handle the chat uses). Footnotes ([^1]) come from remark-gfm and
// need a content index for the hover hint. Everything here is pure or
// idempotent DOM mutation — the annotation highlight pass owns the text-node
// offsets, so mention wrapping may only WRAP (never retype) text.
//
// Workspace paths in prose («Источник истины: docs/spec.md») linkify into
// file links of the shared files-URL convention (FILES_URL_PREFIX + ?path=):
// pure href parsing/building — no IPC; the platform resolves, previews and
// downloads the file behind the URL (web: kernel storage API with the auth
// header).

export interface FootnoteDef {
  label: string
  text: string
}

// Like GitHub: a definition line «[^label]: text» continues over the
// following lines until a blank line (lazy continuation, dedented).
const FOOTNOTE_DEF_RE = /^\[\^([^\]\s]+)\]:\s?(.*)$/

function stripInlineMarkdown(raw: string): string {
  return raw
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/`([^`]+)`/g, '$1')
    .replace(/[*_~]{1,3}([^*_~]+)[*_~]{1,3}/g, '$1')
    .replace(/<[^>]+>/g, '')
    .trim()
}

/** The footnote definitions of a document, source order. Code fences never
 *  contribute; multi-line definitions fold into one hint text. */
export function parseFootnotes(content: string): FootnoteDef[] {
  const out: FootnoteDef[] = []
  const lines = content.split('\n')
  let inFence = false
  let fenceMarker = ''
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    if (inFence) {
      if (line.trim().startsWith(fenceMarker)) { inFence = false; fenceMarker = '' }
      continue
    }
    const fence = line.match(/^\s{0,3}(`{3,}|~{3,})/)
    if (fence) { fenceMarker = fence[1][0].repeat(3); inFence = true; continue }
    const def = line.match(FOOTNOTE_DEF_RE)
    if (def) {
      const parts = [def[2]]
      // Lazy continuation: every non-blank, non-definition line after the
      // definition belongs to it until a blank line closes the block.
      let j = i + 1
      while (j < lines.length && lines[j].trim() !== '' && !FOOTNOTE_DEF_RE.test(lines[j])) {
        parts.push(lines[j].replace(/^\s{1,4}/, ''))
        i = j
        j++
      }
      out.push({ label: def[1], text: stripInlineMarkdown(parts.join(' ')) })
    }
  }
  return out
}

/** Footnote labels in first-REFERENCE order (definitions don't count). The
 *  rendered superscripts are numbered 1..n in exactly this order, and their
 *  hrefs carry the matching number (user-content-fn-N). */
export function footnoteReferenceOrder(content: string): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  let inFence = false
  let fenceMarker = ''
  for (const line of content.split('\n')) {
    if (inFence) {
      if (line.trim().startsWith(fenceMarker)) { inFence = false; fenceMarker = '' }
      continue
    }
    const fence = line.match(/^\s{0,3}(`{3,}|~{3,})/)
    if (fence) { fenceMarker = fence[1][0].repeat(3); inFence = true; continue }
    if (FOOTNOTE_DEF_RE.test(line)) continue
    for (const match of line.matchAll(/\[\^([^\]\s]+)\]/g)) {
      const label = match[1]
      if (!seen.has(label)) { seen.add(label); out.push(label) }
    }
  }
  return out
}

/** number (from the rendered user-content-fn-N href) → hint text. */
export function footnoteIndex(content: string): string[] {
  const defs = new Map(parseFootnotes(content).map((def) => [def.label, def.text]))
  return footnoteReferenceOrder(content).map((label) => defs.get(label) ?? '')
}

// Mention ids never end in punctuation — «@artifact:a3.» at a sentence end
// is a3, not a3. (ids are letters, digits and dashes per the registry).
export const ARTIFACT_MENTION_RE = /@artifact:([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9_-])?)/g

/** «artifact:a1», «artifact://a1» → 'a1'; anything else → null. */
export function artifactIdFromHref(href: string | null | undefined): string | null {
  const match = /^artifact:(?:\/\/)?([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9_-])?)$/.exec(href ?? '')
  return match ? match[1] : null
}

// Mentions may reference artifacts not present in the loaded catalog page;
// the caller fetches those titles once and caches them.
export interface ArtifactRefInfo {
  title: string
  status?: string
  version?: number
}

export type ArtifactRefResolver = (id: string) => ArtifactRefInfo | undefined

/** Wrap @artifact:<id> mentions in the rendered body into anchors. Text is
 *  wrapped verbatim (never retyped — annotation offsets are text-offsets),
 *  so the chip label stays the raw mention; the hover hint carries the
 *  title. Idempotent: existing .artifact-mention anchors are skipped, and
 *  mentions inside code, links or the footnotes block stay inert. */
export function linkifyArtifactMentions(root: HTMLElement): void {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, {
    acceptNode: (node) => {
      const parent = (node as Text).parentElement
      if (!parent) return NodeFilter.FILTER_REJECT
      if (parent.closest('a, code, pre, [data-footnotes]')) return NodeFilter.FILTER_REJECT
      return NodeFilter.FILTER_ACCEPT
    },
  })
  const targets: Array<{ node: Text; ranges: Array<{ from: number; to: number; id: string }> }> = []
  let node: Node | null
  while ((node = walker.nextNode())) {
    const text = node.textContent ?? ''
    const ranges: Array<{ from: number; to: number; id: string }> = []
    for (const match of text.matchAll(ARTIFACT_MENTION_RE)) {
      const index = match.index ?? 0
      ranges.push({ from: index, to: index + match[0].length, id: match[1] })
    }
    if (ranges.length > 0) targets.push({ node: node as Text, ranges })
  }
  // Wrap from the end: earlier offsets stay valid while later ones wrap.
  for (const { node: textNode, ranges } of targets) {
    for (const { from, to, id } of [...ranges].reverse()) {
      const anchor = document.createElement('a')
      anchor.className = 'artifact-mention'
      anchor.dataset.artifactId = id
      // A real href keeps the chip focusable and lets the delegated handlers
      // treat it exactly like a markdown artifact: link.
      anchor.href = `artifact:${id}`
      const range = document.createRange()
      range.setStart(textNode, from)
      range.setEnd(textNode, to)
      try { range.surroundContents(anchor) } catch { /* mention split across nodes — stays plain text */ }
    }
  }
}

/** Undo linkifyArtifactMentions (before the next wrap pass). */
export function stripArtifactMentions(root: HTMLElement): void {
  root.querySelectorAll('a.artifact-mention').forEach((anchor) => {
    const parent = anchor.parentNode
    if (!parent) return
    while (anchor.firstChild) parent.insertBefore(anchor.firstChild, anchor)
    anchor.remove()
    parent.normalize()
  })
}

/** Artifact ids referenced by the document (mentions + artifact: links),
 *  source order, deduplicated — the fetch-title queue. */
export function referencedArtifactIds(content: string): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  const push = (id: string) => { if (!seen.has(id)) { seen.add(id); out.push(id) } }
  let inFence = false
  let fenceMarker = ''
  for (const line of content.split('\n')) {
    if (inFence) {
      if (line.trim().startsWith(fenceMarker)) { inFence = false; fenceMarker = '' }
      continue
    }
    const fence = line.match(/^\s{0,3}(`{3,}|~{3,})/)
    if (fence) { fenceMarker = fence[1][0].repeat(3); inFence = true; continue }
    for (const match of line.matchAll(ARTIFACT_MENTION_RE)) push(match[1])
    for (const match of line.matchAll(/\]\(artifact:(?:\/\/)?([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9_-])?)\)/g)) push(match[1])
  }
  return out
}

// ── Workspace paths in prose → file links ─────────────────────────────────

// The shared files-URL convention: a workspace file link carries the
// area-relative path in the query. The platform markdown renderer parses the
// href back (pathFromFilesUrl) and routes the click to its file preview.
export const FILES_URL_PREFIX = '/kernel-api/v1/workspace/projects/'

// Segments that must never be linkified: fenced code blocks and markdown
// links/images. A `![alt](/workspace/x.png)` or `[text](docs/x.md)` is ALREADY
// a link: wrapping the path inside its parentheses nests one markdown link
// inside another, the renderer decodes it as literal text (the «картинки
// перестали рендериться» regression of the artifacts linkify pass) — so link
// syntax splits out untouched. Fenced blocks stay code — their paths are
// examples, not references.
const FENCED_SEGMENT_RE = /(```[\s\S]*?```|~~~[\s\S]*?~~~)/g
const MARKDOWN_LINK_SEGMENT_RE = /(!\[[^\]]*\]\([^)]*\)|\[[^\]]*\]\([^)]*\))/g
// Inline code spans are the OPPOSITE: «файл в `docs/spec.md`» and "как код
// оформил" are exactly how people and agents point at files — a span whose
// content contains a workspace path is unwrapped and its paths linkified
// (a markdown link INSIDE the backticks would render as literal text, so the
// span loses its ticks around the link). Spans without a path stay verbatim.
const INLINE_CODE_SEGMENT_RE = /(`[^`\n]+`)/g

// A workspace path referenced in prose. Three shapes: the sandbox-absolute
// form agents write ("/workspace/out/report.md", "workspace/inbox/file.zip"),
// a root-absolute form inside the workspace — «/docs/client-vulns-inventory.md»
// (leading slash, at least one directory step, a real extension: /etc/hosts or
// /api/v1/events stay untouched) — and a bare relative path
// ("scripts/fetch-mcp-secrets.mjs") with the same directory+extension floor,
// so prose like "v1.2.3" or "github.com/org/repo" stays untouched. The leading
// boundary avoids mid-word matches; markdown emphasis characters (* _ ~ = +)
// are boundaries too — bolded file names ("**docs/spec.md**", the most common
// shape in agent answers and artifact bodies) must linkify; a URL never
// matches because ":" is neither a boundary nor a path character.
const WORKSPACE_PATH_RE = /(^|[\s(\[<"«'*_~=+])(\/?workspace\/[A-Za-z0-9][A-Za-z0-9._/-]*|\/(?:[A-Za-z0-9_-]+\/)+[A-Za-z0-9_.-]+\.[A-Za-z0-9]{2,12}|[A-Za-z0-9_-]+(?:\/[A-Za-z0-9_.-]+)+\.[A-Za-z0-9]{2,12})/g

// The path the file API resolves inside the project's workspace area: it is
// always area-relative ("out/report.md"). Stripped: a leading "/workspace",
// the bare "workspace/" form and the root-absolute leading slash — otherwise
// "/docs/x.md" and "workspace/inbox/f.zip" 404 — and the href matches what
// the storage file route expects as well.
function fileApiPath(path: string): string {
	return path.replace(/^\/?workspace\//, '').replace(/^\//, '')
}

// Turns workspace paths outside fenced blocks and markdown links into real
// download/preview links — including inside inline code spans, the form
// people and agents use most («как код оформил»).
export function linkifyWorkspacePaths(content: string, projectId: string): string {
	return content
		.split(FENCED_SEGMENT_RE)
		.map((segment, index) => {
			if (index % 2 === 1) return segment
			return segment
				.split(MARKDOWN_LINK_SEGMENT_RE)
				.map((part, partIndex) => (partIndex % 2 === 1 ? part : linkifyPlainPaths(part, projectId)))
				.join('')
		})
		.join('')
}

// The outer transform of one plain-text piece: wrap bare workspace paths, and
// unwrap inline code spans that contain a FILE path (the span's backticks
// would render a markdown link as literal text). A code span with a pathless
// object (`ls /workspace/out` — a directory, a command) stays verbatim.
function linkifyPlainPaths(segment: string, projectId: string): string {
	return segment
		.split(INLINE_CODE_SEGMENT_RE)
		.map((chunk, index) => {
			if (index % 2 === 1) {
				const inner = chunk.slice(1, -1)
				// A pure path span — the WHOLE code span is one /workspace
				// path (the most common artifact-reference shape, often a
				// DIRECTORY: «артефакты — в `/workspace/reports/x/`») —
				// unwraps to a link even without an extension. Spans with
				// extra words (a command «ls /workspace/out», prose) keep
				// their code styling unless they hold a file path.
				if (/^\s*\/?workspace\/\S+\/?\s*$/.test(inner) || containsFilePath(inner)) {
					WORKSPACE_PATH_RE.lastIndex = 0
					return wrapPaths(inner, projectId)
				}
				return chunk
			}
			return wrapPaths(chunk, projectId)
		})
		.join('')
}

// containsFilePath reports whether the text holds a workspace path that ends
// in a file (the last segment carries an extension): those are references a
// reader can open. Directory-ish and command-like spans stay code.
function containsFilePath(text: string): boolean {
	const re = new RegExp(WORKSPACE_PATH_RE.source, 'g')
	let match: RegExpExecArray | null
	while ((match = re.exec(text)) !== null) {
		const last = (match[2].split('/').pop() ?? '')
		if (/\.[A-Za-z0-9]{2,12}$/.test(last)) return true
	}
	return false
}

// wrapPaths wraps every bare workspace path of one plain-text piece into a
// markdown link. Trailing punctuation (a sentence dot, an underscore run)
// stays outside the link; a trailing SLASH survives into the link's path
// parameter — it marks a DIRECTORY, which the click handlers open in the
// storage browser instead of trying to download.
function wrapPaths(text: string, projectId: string): string {
	return text.replace(WORKSPACE_PATH_RE, (_match, lead: string, rawPath: string) => {
		const isDir = /\/$/.test(rawPath)
		const path = rawPath.replace(/[._/-]+$/, '')
		const trail = rawPath.slice(path.length)
		const target = isDir ? `${fileApiPath(path)}/` : fileApiPath(path)
		const url = `${FILES_URL_PREFIX}${encodeURIComponent(projectId)}/files?path=${encodeURIComponent(target)}`
		return `${lead}[${rawPath.replace(/[._-]+$/, '')}](${url})${trail}`
	})
}

/** The workspace path behind a files-URL href (or null — a foreign link). */
export function pathFromFilesUrl(href: string): string | null {
  try {
    if (!href.startsWith(FILES_URL_PREFIX)) return null
    const url = new URL(href, window.location.origin)
    return url.searchParams.get('path')
  } catch {
    return null
  }
}
