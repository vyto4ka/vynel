import { useCallback, useEffect, useRef, useState } from 'react'
import { get, PortCheckResult } from './api'
import { Badge } from './ui'
import { t } from './i18n'

export type PortSettingKey = 'sub.port' | 'web.port'

export interface PortCheckState {
  checking: boolean
  result: PortCheckResult | null
  error: string | null
  recheck: () => void
}

// Live check of whether a public panel/subscription port is free on the server.
export function usePortCheck(settingKey: PortSettingKey, rawValue: string, active: boolean, bind?: string): PortCheckState {
  const [checking, setChecking] = useState(false)
  const [result, setResult] = useState<PortCheckResult | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [nonce, setNonce] = useState(0)
  const immediateRef = useRef(false)

  const recheck = useCallback(() => {
    immediateRef.current = true
    setNonce((n) => n + 1)
  }, [])

  useEffect(() => {
    if (!active) {
      setChecking(false)
      setResult(null)
      setError(null)
      return
    }
    const trimmed = rawValue.trim()
    if (trimmed !== '') {
      if (!/^\d+$/.test(trimmed)) {
        setChecking(false)
        setResult(null)
        setError(t('settings.port_invalid_range'))
        return
      }
      const num = Number(trimmed)
      if (!Number.isInteger(num) || num < 1 || num > 65535) {
        setChecking(false)
        setResult(null)
        setError(t('settings.port_invalid_range'))
        return
      }
    }

    const ac = new AbortController()
    const delay = immediateRef.current ? 0 : 350
    immediateRef.current = false
    setChecking(true)
    setError(null)

    const timer = setTimeout(async () => {
      try {
        const qs = new URLSearchParams({ key: settingKey, port: trimmed })
        if (bind) qs.set('bind', bind)
        const r = await get<PortCheckResult>(`settings/check-port?${qs.toString()}`, ac.signal)
        if (!ac.signal.aborted) {
          setResult(r)
          setError(null)
        }
      } catch (e: unknown) {
        if (ac.signal.aborted) return
        setResult(null)
        setError(e instanceof Error ? e.message : t('common.error'))
      } finally {
        if (!ac.signal.aborted) setChecking(false)
      }
    }, delay)

    return () => {
      clearTimeout(timer)
      ac.abort()
    }
  }, [settingKey, rawValue, active, bind, nonce])

  return { checking, result, error, recheck }
}

export function PortCheckStatus({ state }: { state: PortCheckState }) {
  const { checking, result, error } = state
  if (!checking && !result && !error) return null
  return (
    <div className="row" style={{ gap: 8, marginTop: 8, fontVariantNumeric: 'tabular-nums' }}>
      {checking ? (
        <Badge>{t('settings.port_checking')}</Badge>
      ) : error ? (
        <Badge color="red" dot>{error}</Badge>
      ) : result ? (
        result.available ? (
          <>
            <Badge color="green" dot>
              {result.current
                ? t('settings.port_status_current')
                : result.shared
                  ? t('settings.port_status_shared')
                  : t('settings.port_status_free')}
            </Badge>
            <span className="muted small">
              <span className="mono">:{result.port}</span>
              {result.reason && !result.current ? ` — ${result.reason}` : ''}
            </span>
          </>
        ) : (
          <>
            <Badge color="red" dot>{t('settings.port_status_busy')}</Badge>
            <span className="small text-2">
              {result.reason || t('settings.port_status_busy')}
              {result.owner ? <>{' '}<span className="mono muted">({result.owner})</span></> : null}
            </span>
          </>
        )
      ) : null}
    </div>
  )
}
