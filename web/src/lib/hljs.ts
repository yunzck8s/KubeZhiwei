// 共享 highlight.js 语言注册单例，供 CodeBlock、CodeView、StreamingDiffViewer 复用。
import hljs from 'highlight.js/lib/core'
import javascript from 'highlight.js/lib/languages/javascript'
import typescript from 'highlight.js/lib/languages/typescript'
import css from 'highlight.js/lib/languages/css'
import xml from 'highlight.js/lib/languages/xml'
import json from 'highlight.js/lib/languages/json'
import yaml from 'highlight.js/lib/languages/yaml'
import go from 'highlight.js/lib/languages/go'
import python from 'highlight.js/lib/languages/python'
import bash from 'highlight.js/lib/languages/bash'
import sql from 'highlight.js/lib/languages/sql'
import dockerfile from 'highlight.js/lib/languages/dockerfile'
import markdown from 'highlight.js/lib/languages/markdown'
import plaintext from 'highlight.js/lib/languages/plaintext'

let registered = false

export function ensureHljsLanguages(): typeof hljs {
  if (!registered) {
    hljs.registerLanguage('javascript', javascript)
    hljs.registerLanguage('js', javascript)
    hljs.registerLanguage('jsx', javascript)
    hljs.registerLanguage('typescript', typescript)
    hljs.registerLanguage('ts', typescript)
    hljs.registerLanguage('tsx', typescript)
    hljs.registerLanguage('css', css)
    hljs.registerLanguage('xml', xml)
    hljs.registerLanguage('html', xml)
    hljs.registerLanguage('svg', xml)
    hljs.registerLanguage('json', json)
    hljs.registerLanguage('yaml', yaml)
    hljs.registerLanguage('yml', yaml)
    hljs.registerLanguage('go', go)
    hljs.registerLanguage('golang', go)
    hljs.registerLanguage('python', python)
    hljs.registerLanguage('py', python)
    hljs.registerLanguage('bash', bash)
    hljs.registerLanguage('sh', bash)
    hljs.registerLanguage('shell', bash)
    hljs.registerLanguage('sql', sql)
    hljs.registerLanguage('dockerfile', dockerfile)
    hljs.registerLanguage('markdown', markdown)
    hljs.registerLanguage('md', markdown)
    hljs.registerLanguage('plaintext', plaintext)
    hljs.registerLanguage('text', plaintext)
    registered = true
  }
  return hljs
}

export function highlightCodeSafe(code: string, lang = 'plaintext'): string {
  const engine = ensureHljsLanguages()
  const norm = lang.trim().toLowerCase() || 'plaintext'
  const language = engine.getLanguage(norm) ? norm : 'plaintext'
  try {
    return engine.highlight(code, { language }).value
  } catch {
    return engine.highlight(code, { language: 'plaintext' }).value
  }
}

export function highlightLinesSafe(code: string, lang = 'plaintext'): string[] {
  const lines = code.replace(/\r\n/g, '\n').split('\n')
  return lines.map((line) => (line.length > 0 ? highlightCodeSafe(line, lang) : ''))
}
