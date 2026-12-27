// 执行权限模式选择器 (PermissionPicker) · @base-ui/react/menu
import { useState } from 'react'
import { Menu } from '@base-ui/react/menu'
import { Check, ChevronDown, Hand, ListChecks, Lock, ShieldAlert } from 'lucide-react'
import type { PermissionMode } from '../../api/ai'
import {
  normalizeUiPermissionMode,
  PERMISSION_MODES,
  type PermissionModeIconKind,
  type UiPermissionMode,
} from '../../lib/permissionModes'
import { Tooltip, TooltipContent, TooltipTrigger } from '../ui/tooltip'

function ShieldTerminalIcon({ size = 15 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 18 18" fill="none" aria-hidden="true" style={{ display: 'block', flexShrink: 0 }}>
      <path
        d="M9 1.75L3.25 4.1v4.4c0 3.74 2.45 7.06 5.75 7.75 3.3-.69 5.75-4.01 5.75-7.75V4.1L9 1.75Z"
        stroke="currentColor"
        strokeWidth="1.45"
        strokeLinejoin="round"
      />
      <path
        d="M6.4 7.1L8.15 8.65 6.4 10.2M9.2 10.5h2.35"
        stroke="currentColor"
        strokeWidth="1.45"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  )
}

function PermissionModeIcon({ kind, size = 15 }: { kind: PermissionModeIconKind; size?: number }) {
  if (kind === 'list-checks') return <ListChecks size={size} strokeWidth={1.8} aria-hidden="true" style={{ flexShrink: 0 }} />
  if (kind === 'hand') return <Hand size={size} strokeWidth={1.8} aria-hidden="true" style={{ flexShrink: 0 }} />
  if (kind === 'shield-alert') {
    return <ShieldAlert size={size} strokeWidth={1.8} aria-hidden="true" style={{ flexShrink: 0 }} />
  }
  return <ShieldTerminalIcon size={size} />
}

export function PermissionPicker({
  value,
  onChange,
  disabled,
  canBypassPermissions = true,
  allowedModes,
  lockedReadOnly = false,
  side = 'top',
}: {
  value: PermissionMode
  onChange: (v: UiPermissionMode) => void
  disabled?: boolean
  canBypassPermissions?: boolean
  allowedModes?: string[]
  lockedReadOnly?: boolean
  side?: 'top' | 'bottom'
}) {
  const [open, setOpen] = useState(false)
  const uiValue = normalizeUiPermissionMode(value, canBypassPermissions)
  const cur = PERMISSION_MODES.find((m) => m.v === uiValue)!
  const triggerColor = cur.danger ? 'var(--cds-high)' : 'var(--cds-text-secondary)'

  if (lockedReadOnly) {
    return (
      <Tooltip>
        <TooltipTrigger
          delay={200}
          render={
            <span
              data-cds="PermissionPicker"
              data-readonly-lock="true"
              className="inline-flex h-[24px] shrink-0 items-center gap-1 rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-2 text-caption font-medium text-[var(--cds-text-tertiary)]"
              aria-label="执行权限：只读模式"
            >
              <Lock size={12} aria-hidden="true" />
              <span>只读模式</span>
            </span>
          }
        />
        <TooltipContent side={side}>当前账号仅具备只读诊断权限，所有写操作与 Shell 均已禁用</TooltipContent>
      </Tooltip>
    )
  }

  return (
    <Menu.Root open={open} onOpenChange={(next) => !disabled && setOpen(next)}>
      {/* 菜单展开时禁用提示（迁移前写法 title=undefined）；Tooltip 树保持稳定，避免 Menu.Trigger 在展开瞬间被重挂 */}
      <Tooltip disabled={open}>
        <TooltipTrigger
          delay={300}
          render={
            <span style={{ display: 'inline-flex', flexShrink: 0 }}>
              <Menu.Trigger
                type="button"
                disabled={disabled}
                data-cds="PermissionPicker"
                data-danger={cur.danger ? 'true' : 'false'}
                className="cds-permission-pill-trigger"
                style={{ color: triggerColor }}
                aria-label={`执行权限：${cur.label}`}
              >
                <PermissionModeIcon kind={cur.icon} size={14} />
                <span>{cur.label}</span>
                <ChevronDown
                  size={12}
                  className="cds-picker-chevron"
                  style={{
                    opacity: 0.72,
                    transform: open ? 'rotate(180deg)' : undefined,
                  }}
                  aria-hidden="true"
                />
              </Menu.Trigger>
            </span>
          }
        />
        <TooltipContent side={side}>{`${cur.label}：${cur.desc}`}</TooltipContent>
      </Tooltip>

      <Menu.Portal>
        <Menu.Positioner
          side={side}
          align="end"
          sideOffset={8}
          collisionPadding={10}
          collisionAvoidance={{ side: 'flip', align: 'shift', fallbackAxisSide: 'none' }}
          className="cds-base-positioner"
        >
          <Menu.Popup
            className="cds-base-popup cds-permission-menu-popup"
            style={{ width: 256, maxWidth: 'calc(100vw - 24px)' }}
          >
            {PERMISSION_MODES.map((m) => {
              const selected = m.v === uiValue
              const deniedByList = Array.isArray(allowedModes) && allowedModes.length > 0 && !allowedModes.includes(m.v)
              const itemDisabled = Boolean((m.requiresSuperAdmin && !canBypassPermissions) || deniedByList)
              const desc = itemDisabled
                ? m.requiresSuperAdmin
                  ? '仅超级管理员可启用完全访问权限'
                  : '当前账号无权使用此权限模式'
                : m.desc
              const titleColor = m.danger ? 'var(--cds-high)' : 'var(--cds-text-primary)'
              const descColor = m.danger
                ? 'color-mix(in srgb, var(--cds-high) 82%, transparent)'
                : 'var(--cds-text-tertiary)'
              const iconColor = m.danger ? 'var(--cds-high)' : 'var(--cds-text-secondary)'

              return (
                <Menu.Item
                  key={m.v}
                  disabled={itemDisabled}
                  className="cds-base-menu-item cds-permission-menu-item"
                  data-selected={selected ? 'true' : 'false'}
                  data-danger={m.danger ? 'true' : 'false'}
                  onClick={() => {
                    if (itemDisabled) return
                    onChange(m.v)
                    setOpen(false)
                  }}
                >
                  <span className="cds-permission-menu-icon" style={{ color: iconColor }}>
                    <PermissionModeIcon kind={m.icon} size={14} />
                  </span>
                  <div style={{ flex: 1, minWidth: 0 }}>
                    <div
                      style={{
                        fontSize: 12,
                        fontWeight: 'var(--cds-wght-semibold)',
                        lineHeight: 1.3,
                        color: titleColor,
                      }}
                    >
                      {m.label}
                    </div>
                    <div
                      style={{
                        fontSize: 11,
                        lineHeight: 1.35,
                        marginTop: 1,
                        color: descColor,
                      }}
                    >
                      {desc}
                    </div>
                  </div>
                  <span className="cds-permission-menu-check" style={{ color: titleColor }}>
                    {selected && <Check size={13} strokeWidth={2.1} aria-hidden="true" />}
                  </span>
                </Menu.Item>
              )
            })}
          </Menu.Popup>
        </Menu.Positioner>
      </Menu.Portal>
    </Menu.Root>
  )
}
