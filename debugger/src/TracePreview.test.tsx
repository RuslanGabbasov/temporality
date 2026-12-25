import { describe, expect, it } from 'vitest'
import { tracePreviewOf } from './TracePreview'

// The persisted-original preview (kernel/agent traceimages.go): tool.completed
// events of image tools carry an `images` array — in describe-only mode this
// is the ONLY visual record of what the agent actually saw, so the mapping
// from event to preview request is a contract worth pinning.
describe('tracePreviewOf: persisted trace images', () => {
  const run = 'run-42'

  it('maps a tool.completed event with images onto a trace-image request', () => {
    const request = tracePreviewOf({
      type: 'tool.completed',
      context: { run },
      data: {
        tool: 'browser',
        output: 'image attached: image/png 1568x882 … [describe-only mode …]',
        images: [{ name: 'frame-1call-7-0.png', mime_type: 'image/png', width: 1568, height: 882, bytes: 74666 }],
      },
    })
    expect(request).toEqual({
      kind: 'trace-image',
      run,
      images: [{ name: 'frame-1call-7-0.png', mime_type: 'image/png', width: 1568, height: 882, bytes: 74666 }],
    })
  })

  it('prefers persisted images over the workspace-path preview of the same tool', () => {
    const request = tracePreviewOf({
      type: 'tool.completed',
      context: { run },
      data: {
        tool: 'view_image',
        arguments: '{"path":"/workspace/shot.png"}',
        images: [{ name: 'op-0.png' }],
      },
    })
    expect(request?.kind).toBe('trace-image')
  })

  it('ignores images on tool.started — the originals exist only after completion', () => {
    const request = tracePreviewOf({
      type: 'tool.started',
      context: { run },
      data: { tool: 'browser', arguments: '{"action":"screenshot"}', images: [{ name: 'op-0.png' }] },
    })
    expect(request).toBeNull()
  })

  it('falls back to the workspace path for older view_image events without refs', () => {
    const request = tracePreviewOf({
      type: 'tool.completed',
      context: { run },
      data: { tool: 'view_image', arguments: '{"path":"/workspace/shot.png"}' },
    })
    expect(request).toEqual({ kind: 'image', path: 'shot.png' })
  })

  it('drops malformed refs instead of rendering a broken preview', () => {
    const request = tracePreviewOf({
      type: 'tool.completed',
      context: { run },
      data: { tool: 'browser', images: [{ mime_type: 'image/png' }, 'garbage', { name: '' }] },
    })
    expect(request).toBeNull()
  })

  it('requires a run id — without one the endpoint cannot be addressed', () => {
    const request = tracePreviewOf({
      type: 'tool.completed',
      data: { tool: 'browser', images: [{ name: 'op-0.png' }] },
    })
    expect(request).toBeNull()
  })

  it('keeps the file-fragment preview for write_file', () => {
    const request = tracePreviewOf({
      type: 'tool.completed',
      context: { run },
      data: { tool: 'write_file', arguments: '{"path":"a.txt","content":"hello"}' },
    })
    expect(request).toEqual({ kind: 'file', path: 'a.txt', content: 'hello' })
  })
})
