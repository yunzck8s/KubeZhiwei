import type { ITheme } from '@xterm/xterm'
import type { HostAsset } from '../../api/hosts'

export const CDS_DARK_TERM_THEME: ITheme = {
  background: '#0b0b0b',
  foreground: '#f5f5f3',
  cursor: '#d97757',
  selectionBackground: 'rgba(217, 119, 87, 0.32)',
  black: '#383835',
  red: '#f87171',
  green: '#3fb950',
  yellow: '#e39e36',
  blue: '#60a5fa',
  magenta: '#a78bfa',
  cyan: '#38bdf8',
  white: '#c9c8be',
  brightBlack: '#6d6b67',
  brightRed: '#fca5a5',
  brightGreen: '#4ade80',
  brightYellow: '#facc15',
  brightBlue: '#93c5fd',
  brightMagenta: '#c4b5fd',
  brightCyan: '#7dd3fc',
  brightWhite: '#ffffff',
}

export const CDS_LIGHT_TERM_THEME: ITheme = {
  background: '#f9f9f7',
  foreground: '#151515',
  cursor: '#c6613f',
  selectionBackground: 'rgba(198, 97, 63, 0.24)',
  black: '#151515',
  red: '#d1242f',
  green: '#1a7f37',
  yellow: '#c26d17',
  blue: '#2563eb',
  magenta: '#7c3aed',
  cyan: '#0284c7',
  white: '#6d6b67',
  brightBlack: '#454442',
  brightRed: '#b91c1c',
  brightGreen: '#15803d',
  brightYellow: '#b45309',
  brightBlue: '#1d4ed8',
  brightMagenta: '#6d28d9',
  brightCyan: '#0369a1',
  brightWhite: '#52514e',
}

// eslint-disable-next-line no-control-regex
export const ANSI_STRIP_REGEX = /\x1B\[[0-?]*[ -/]*[@-~]/g

export interface TerminalSessionTab {
  tabId: string
  host: HostAsset
  status: 'connecting' | 'connected' | 'closed' | 'error'
  sshUser?: string
  blockedCmd?: { command: string; reason: string } | null
  reconnectSeq: number
}

export type SplitMode = 'single' | 'vsplit' | 'hsplit'
export type RightToolTab = 'sftp' | 'quick_cmd'

export interface SessionRuntimeHandle {
  sendStdin: (data: string) => boolean
  confirmBlocked: () => void
  cancelBlocked: () => void
  clear: () => void
  getPlainBuffer: () => string
  setFontSize: (size: number) => void
  fit: () => void
}
