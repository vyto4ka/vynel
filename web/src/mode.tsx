import { createContext, ReactNode, useCallback, useContext, useEffect, useState } from 'react'

// Interface mode: two honest modes without the middle clutter.
// «Обычный» ('basic') is a clean daily dashboard (users, groups, tariffs, nodes, subscription page & simple routes);
// «Инженерный» ('engineer') unlocks full Config-First control (Xray base per node, Raw Inbound,
// compiled xray.json + nginx.conf + diff, protocol blueprints, client YAML/JSON configs and live subscription simulator).
export type Mode = 'basic' | 'engineer'

const key = 'vynel.mode'
const demoKey = 'vynel.demo'
const Ctx = createContext<{ mode: Mode; setMode: (m: Mode) => void; demo: boolean; setDemo: (v: boolean) => void }>({
  mode: 'basic',
  setMode: () => {},
  demo: false,
  setDemo: () => {},
})

export const modeRank: Record<Mode, number> = { basic: 0, engineer: 1 }

function load(): Mode {
  try {
    const v = localStorage.getItem(key)
    if (v === 'basic' || v === 'engineer') return v
    // Миграция со старых значений: pro / advanced → engineer, остальное → basic.
    if (v === 'pro' || v === 'advanced') return 'engineer'
  } catch {
    /* приватный режим */
  }
  return 'basic'
}

function loadDemo(): boolean {
  try {
    return localStorage.getItem(demoKey) === '1'
  } catch {
    return false
  }
}

export function ModeProvider({ children }: { children: ReactNode }) {
  const [mode, set] = useState<Mode>(load)
  const [demo, setDemoState] = useState<boolean>(loadDemo)
  const setMode = useCallback((m: Mode) => {
    set(m)
    try { localStorage.setItem(key, m) } catch { /* приватный режим */ }
  }, [])
  const setDemo = useCallback((v: boolean) => {
    setDemoState(v)
    try {
      if (v) localStorage.setItem(demoKey, '1')
      else localStorage.removeItem(demoKey)
    } catch { /* приватный режим */ }
  }, [])
  return <Ctx.Provider value={{ mode, setMode, demo, setDemo }}>{children}</Ctx.Provider>
}

export const useMode = () => useContext(Ctx)
export const useDemo = () => {
  const { demo, setDemo } = useContext(Ctx)
  return { demo, setDemo }
}
export const useEngineer = () => useContext(Ctx).mode === 'engineer'
export const useAdvanced = useEngineer

export function useAtLeast(m: Mode): boolean {
  return modeRank[useContext(Ctx).mode] >= modeRank[m]
}

const NON_TLD = new Set([
  'json', 'conf', 'yaml', 'yml', 'html', 'htm', 'dat', 'db', 'sql', 'log',
  'service', 'tar', 'gz', 'sh', 'txt', 'crt', 'key', 'pem', 'sock', 'toml',
  'ini', 'css', 'js', 'ts', 'wasm', 'pb', 'go', 'localdomain',
])

const IPV4_RE = /\b(?:25[0-5]|2[0-4]\d|1?\d?\d)(?:\.(?:25[0-5]|2[0-4]\d|1?\d?\d)){3}(?:\/\d{1,2})?\b/g
const IPV6_RE = /(?:[0-9a-fA-F]{1,4}:){7}[0-9a-fA-F]{1,4}(?:\/\d{1,3})?|(?:[0-9a-fA-F]{1,4}:){1,7}:[0-9a-fA-F:]{0,34}(?:\/\d{1,3})?|::(?:[0-9a-fA-F]{1,4}:){0,6}[0-9a-fA-F]{1,4}(?:\/\d{1,3})?/g
const DOMAIN_RE = /\b(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+([a-zA-Z]{2,24})\b/g

// scrubDemoText скрывает IPv4/IPv6-адреса и доменные имена в произвольных текстах/конфигах в режиме демонстрации.
export function scrubDemoText(text: string): string {
  if (!text) return text
  return text
    .replace(IPV4_RE, '•••')
    .replace(IPV6_RE, '•••')
    .replace(DOMAIN_RE, (full, tld: string) => {
      if (NON_TLD.has(tld.toLowerCase())) return full
      if (/[a-z][A-Z]/.test(full)) return full
      if (full.startsWith('net.') && (full.includes('ipv4.') || full.includes('ipv6.') || full.includes('core.'))) return full
      return '•••'
    })
}

// Флаг «режим уже выбирали» (экран первого входа показывается один раз).
const chosenKey = 'vynel.mode.chosen'
export function modeChosen(): boolean {
  try { return localStorage.getItem(chosenKey) === '1' } catch { return true }
}
export function markModeChosen() {
  try { localStorage.setItem(chosenKey, '1') } catch { /* приватный режим */ }
}

// Флаг «я переехал с другой панели»: меняет чеклист на дашборде.
const migrantKey = 'vynel.migrant'
const migrantListeners = new Set<(v: boolean) => void>()

export function isMigrant(): boolean {
  try { return localStorage.getItem(migrantKey) === '1' } catch { return false }
}

export function setMigrant(v: boolean) {
  try { v ? localStorage.setItem(migrantKey, '1') : localStorage.removeItem(migrantKey) } catch { /* приватный режим */ }
  migrantListeners.forEach((fn) => fn(v))
}

export function useMigrant(): [boolean, (v: boolean) => void] {
  const [migrant, setState] = useState(isMigrant)
  useEffect(() => {
    const sync = (v: boolean) => setState(v)
    migrantListeners.add(sync)
    return () => { migrantListeners.delete(sync) }
  }, [])
  return [migrant, setMigrant]
}
