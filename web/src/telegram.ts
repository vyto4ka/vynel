// Мост к Telegram для панели, открытой как Mini App, без загрузки telegram-web-app.js: события
// уходят тем же путём, что у официального скрипта (мобильные приложения, Desktop, веб-версия).

function postEvent(type: string, data: Record<string, unknown> = {}): boolean {
  const w = window as any
  try {
    if (w.TelegramWebviewProxy?.postEvent) {
      w.TelegramWebviewProxy.postEvent(type, JSON.stringify(data))
      return true
    }
    if (w.external && 'notify' in w.external) {
      w.external.notify(JSON.stringify({ eventType: type, eventData: data }))
      return true
    }
    if (window.parent !== window) {
      window.parent.postMessage(JSON.stringify({ eventType: type, eventData: data }), 'https://web.telegram.org')
      return true
    }
  } catch { /* не Telegram */ }
  return false
}

// openExternal открывает ссылку во внешнем браузере (из Mini App) или в новой вкладке.
export function openExternal(url: string) {
  let safe: string
  try {
    const parsed = new URL(url)
    if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') return
    safe = parsed.href
  } catch {
    return
  }
  if (!postEvent('web_app_open_link', { url: safe, try_instant_view: false })) {
    window.open(safe, '_blank', 'noopener,noreferrer')
  }
}

let tgInited = false
let safeTop = 0
let contentTop = 0
let safeBottom = 0
let backButtonHandler: (() => void) | null = null
let backButtonWanted = false
let backButtonSent: boolean | null = null
const closingGuards = new Set<string>()
let closingConfirmSent: boolean | null = null

function applyInsets() {
  const root = document.documentElement
  root.style.setProperty('--tg-top', `${safeTop + contentTop}px`)
  root.style.setProperty('--tg-bottom', `${safeBottom}px`)
}

function handleIncoming(eventType: string, eventData: any) {
  if (eventType === 'back_button_pressed') {
    backButtonHandler?.()
    return
  }
  if (!eventData || typeof eventData !== 'object') return
  if (eventType === 'safe_area_changed') {
    safeTop = Number(eventData.top) || 0
    safeBottom = Number(eventData.bottom) || 0
    applyInsets()
  } else if (eventType === 'content_safe_area_changed') {
    contentTop = Number(eventData.top) || 0
    applyInsets()
  }
}

// syncTelegramThemeColors синхронизирует цвета шапки и фона Telegram Mini App с текущей темой.
export function syncTelegramThemeColors() {
  if (typeof window === 'undefined' || typeof document === 'undefined') return
  if (!tgInited && !document.documentElement.classList.contains('tg-app')) return
  const bg = getComputedStyle(document.documentElement).getPropertyValue('--mantle').trim() || '#191c20'
  postEvent('web_app_set_header_color', { color: bg })
  postEvent('web_app_set_background_color', { color: bg })
}

// setTelegramBackButton показывает/скрывает нативную кнопку «Назад» в Telegram Mini App.
export function setTelegramBackButton(visible: boolean, onClick?: () => void) {
  backButtonWanted = visible
  backButtonHandler = visible ? (onClick ?? null) : null
  if (!tgInited) return
  if (backButtonSent !== visible) {
    backButtonSent = visible
    postEvent('web_app_setup_back_button', { is_visible: visible })
  }
}

// setTelegramClosingGuard управляет подтверждением закрытия Mini App по именованным источникам.
export function setTelegramClosingGuard(source: string, need: boolean) {
  if (need) closingGuards.add(source)
  else closingGuards.delete(source)
  const active = closingGuards.size > 0
  if (!tgInited) return
  if (closingConfirmSent !== active) {
    closingConfirmSent = active
    postEvent('web_app_setup_closing_behavior', { need_confirmation: active })
  }
}

// setTelegramClosingConfirmation включает/выключает подтверждение закрытия Telegram Mini App.
export function setTelegramClosingConfirmation(need: boolean) {
  setTelegramClosingGuard('default', need)
}

// setTelegramFullscreen переключает полноэкранный режим Mini App (Bot API 8.0+: на ПК
// разворачивает окно горизонтально на весь экран, на телефоне — на весь экран с safe-area).
export function setTelegramFullscreen(on: boolean) {
  postEvent(on ? 'web_app_request_fullscreen' : 'web_app_exit_fullscreen')
}

// initTelegramMiniApp инициализирует Mini App: ready, expand, цвета шапки, safe-area и fullscreen.
export function initTelegramMiniApp(fullscreen: boolean) {
  document.documentElement.classList.add('tg-app')
  if (!tgInited) {
    tgInited = true
    // Подписка на события safe-area и BackButton от Telegram Desktop / iOS / Android / Web.
    const w = window as any
    w.Telegram = w.Telegram || {}
    w.Telegram.WebView = w.Telegram.WebView || {}
    const prevReceive = w.Telegram.WebView.receiveEvent
    w.Telegram.WebView.receiveEvent = (eventType: string, eventData: unknown) => {
      handleIncoming(eventType, eventData)
      if (typeof prevReceive === 'function') prevReceive(eventType, eventData)
    }
    window.addEventListener('message', (e) => {
      if (e.source !== window.parent || e.origin !== 'https://web.telegram.org') return
      if (typeof e.data !== 'string') return
      try {
        const msg = JSON.parse(e.data)
        if (msg?.eventType) handleIncoming(msg.eventType, msg.eventData)
      } catch { /* чужое сообщение */ }
    })

    postEvent('web_app_ready')
    postEvent('web_app_expand')
    syncTelegramThemeColors()
    postEvent('web_app_request_safe_area')
    postEvent('web_app_request_content_safe_area')
    if (backButtonWanted) {
      backButtonSent = true
      postEvent('web_app_setup_back_button', { is_visible: true })
    }
    if (closingGuards.size > 0) {
      closingConfirmSent = true
      postEvent('web_app_setup_closing_behavior', { need_confirmation: true })
    }
  }
  if (fullscreen) {
    postEvent('web_app_request_fullscreen')
  }
}
