import { FormEvent, useState } from 'react'
import { del, GeoFileView, get, post } from '../api'
import { ago, bytes } from '../format'
import { Badge, Field, Icon, Loading, Modal, Switch, useAction, useConfirm, useLoad } from '../ui'
import { t } from '../i18n'
import { GeoExplorerModal } from '../components/GeoExplorerModal'

interface GeoPreset {
  id: string
  label: string
  license: string
  url: string
  name: string
  title: string
}

// Проверенные открытые первоисточники (скачиваются напрямую с GitHub Releases в рантайме).
const GEO_PRESETS: GeoPreset[] = [
  {
    id: 'xtls-geoip-lite',
    label: 'XTLS GeoIP Lite',
    license: 'GPL-3.0',
    url: 'https://github.com/XTLS/Xray-rules-dat/releases/latest/download/geoip-lite.dat',
    name: 'xtls-geoip.dat',
    title: 'XTLS GeoIP Lite (in-ru, blacklist-ru)',
  },
  {
    id: 'xtls-geosite',
    label: 'XTLS GeoSite',
    license: 'GPL-3.0',
    url: 'https://github.com/XTLS/Xray-rules-dat/releases/latest/download/geosite.dat',
    name: 'xtls-geosite.dat',
    title: 'XTLS GeoSite (available-only-in-ru, blocked-in-ru)',
  },
  {
    id: 'rnf-geoip',
    label: 'runetfreedom GeoIP',
    license: 'GPL-3.0',
    url: 'https://github.com/runetfreedom/russia-v2ray-rules-dat/releases/latest/download/geoip.dat',
    name: 'runetfreedom-geoip.dat',
    title: 'runetfreedom GeoIP (ru-blocked, re-filter, ru-whitelist)',
  },
  {
    id: 'rnf-geosite',
    label: 'runetfreedom GeoSite',
    license: 'GPL-3.0',
    url: 'https://github.com/runetfreedom/russia-v2ray-rules-dat/releases/latest/download/geosite.dat',
    name: 'runetfreedom-geosite.dat',
    title: 'runetfreedom GeoSite (ru-available-only-inside, refilter)',
  },
  {
    id: 'refilter-geosite',
    label: 'Re-filter GeoSite',
    license: 'MIT',
    url: 'https://github.com/1andrevich/Re-filter-lists/releases/latest/download/geosite.dat',
    name: 'refilter-geosite.dat',
    title: 'Re-filter GeoSite (refilter)',
  },
  {
    id: 'refilter-geoip',
    label: 'Re-filter GeoIP',
    license: 'MIT',
    url: 'https://github.com/1andrevich/Re-filter-lists/releases/latest/download/geoip.dat',
    name: 'refilter-geoip.dat',
    title: 'Re-filter GeoIP (refilter)',
  },
  {
    id: 'geoslim-geoip',
    label: 'geo-slim GeoIP',
    license: 'GPL-3.0',
    url: 'https://github.com/xmaxcher/geo-slim/releases/latest/download/geoip.dat',
    name: 'geoslim-geoip.dat',
    title: 'geo-slim GeoIP (RU slim)',
  },
]

export function GeoFiles() {
  const files = useLoad(() => get<GeoFileView[]>('geo/files'), [], 15000, 'geo-files')
  const act = useAction()
  const confirm = useConfirm()

  const [addOpen, setAddOpen] = useState(false)
  const [url, setUrl] = useState('')
  const [name, setName] = useState('')
  const [title, setTitle] = useState('')
  const [autoUpdate, setAutoUpdate] = useState(true)
  const [replaceSystem, setReplaceSystem] = useState(false)
  const [submitting, setSubmitting] = useState(false)

  const [browseFile, setBrowseFile] = useState<string | null>(null)

  const list = files.data || []
  const missingDefaults = list.some((f) => f.isSystem && !f.available)

  const submitAdd = async (e: FormEvent) => {
    e.preventDefault()
    setSubmitting(true)
    const ok = await act(() => post('geo/files', {
      url: url.trim(),
      name: name.trim(),
      title: title.trim(),
      autoUpdate,
      replaceSystem,
    }), t('warp.geo_added'))
    setSubmitting(false)
    if (ok) {
      setAddOpen(false)
      setUrl('')
      setName('')
      setTitle('')
      setReplaceSystem(false)
      files.reload()
    }
  }

  return (
    <>
      <div className="toolbar" style={{ alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
        <div className="muted small" style={{ flex: 1, minWidth: 220 }}>{t('warp.geo_resources_desc')}</div>
        {missingDefaults && (
          <button
            type="button"
            className="btn"
            onClick={() => act(() => post('geo/files/defaults'), t('warp.geo_defaults_loaded')).then(files.reload)}
          >
            <Icon name="download" /> {t('warp.geo_load_defaults')}
          </button>
        )}
        <button type="button" className="btn primary" onClick={() => setAddOpen(true)}>
          <Icon name="plus" /> {t('warp.geo_add_url')}
        </button>
      </div>

      {!files.data ? <Loading error={files.error} /> : (
        <div className="cards">
          {list.map((f) => {
            const hasMeta = f.available || f.fetchedAt > 0 || f.usedByNodes.length > 0 || !!f.sourceUrl || !!f.lastError
            return (
              <div key={f.name} className="card">
                <div className="card-head">
                  <div>
                    <h3 className="row" style={{ gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
                      <span className="mono">{f.name}</span>
                      <Badge>{f.kind}</Badge>
                      {f.isSystemOverride ? (
                        <Badge color="amber">{t('warp.geo_override_badge')}</Badge>
                      ) : f.isSystem ? (
                        <Badge>{t('warp.geo_system_badge')}</Badge>
                      ) : null}
                      {!f.available && <Badge color="amber">{t('warp.geo_missing')}</Badge>}
                    </h3>
                    <div className="card-sub">{f.title}</div>
                  </div>
                  <div className="row" style={{ gap: 6 }}>
                    {f.available && (
                      <button type="button" className="btn sm" onClick={() => setBrowseFile(f.name)}>
                        <Icon name="search" /> {t('warp.geo_browse')}
                      </button>
                    )}
                    {f.id > 0 && (
                      <button
                        type="button"
                        className="btn sm"
                        onClick={() => act(() => post(`geo/files/${f.id}/refresh`), t('warp.geo_refreshed')).then(files.reload)}
                      >
                        <Icon name="refresh" /> {t('warp.geo_refresh')}
                      </button>
                    )}
                    {f.id > 0 && (
                      <button
                        type="button"
                        className="btn sm danger"
                        onClick={async () => {
                          const msg = f.isSystemOverride
                            ? t('warp.geo_override_reset_confirm', { name: f.name })
                            : t('warp.geo_delete_confirm', { name: f.name })
                          if (await confirm(msg, t('common.delete'))) {
                            act(() => del(`geo/files/${f.id}`), t('warp.geo_deleted')).then(files.reload)
                          }
                        }}
                      >
                        <Icon name="trash" />
                      </button>
                    )}
                  </div>
                </div>

                {hasMeta && (
                  <div className="card-pad">
                    {(f.available || f.fetchedAt > 0 || f.usedByNodes.length > 0) && (
                      <div className="row small muted num" style={{ gap: 14, flexWrap: 'wrap' }}>
                        {f.available && <span>{bytes(f.sizeBytes)}</span>}
                        {f.available && <span>{t('warp.geo_categories_count', { count: f.categoriesCount })}</span>}
                        {f.available && <span>{t('warp.geo_entries_count', { count: f.entriesCount })}</span>}
                        {f.fetchedAt > 0 && <span>{ago(f.fetchedAt)}</span>}
                        {f.usedByNodes.length > 0 && <span>{t('warp.geo_used_by', { nodes: f.usedByNodes.join(', ') })}</span>}
                      </div>
                    )}
                    {f.sourceUrl && (
                      <div className="muted small mono" style={{ marginTop: 6, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={f.sourceUrl}>
                        {f.sourceUrl}
                      </div>
                    )}
                    {f.lastError && (
                      <div className="small" style={{ marginTop: 6, color: 'var(--error)' }}>{f.lastError}</div>
                    )}
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}

      {addOpen && (
        <Modal
          title={t('warp.geo_add_url')}
          onClose={() => setAddOpen(false)}
          footer={
            <>
              <button type="button" className="btn ghost" onClick={() => setAddOpen(false)}>{t('common.cancel')}</button>
              <button type="submit" form="add-geo-form" className="btn primary" disabled={submitting || !url.trim()}>
                <Icon name="download" /> {t('common.save')}
              </button>
            </>
          }
        >
          <form id="add-geo-form" onSubmit={submitAdd}>
            <div style={{ marginBottom: 12 }}>
              <div className="muted small" style={{ marginBottom: 6 }}>{t('warp.geo_presets_label')}</div>
              <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                {GEO_PRESETS.map((p) => {
                  const active = url.trim() === p.url
                  return (
                    <button
                      key={p.id}
                      type="button"
                      className={'chip-btn' + (active ? ' on' : '')}
                      title={`${p.title} · ${p.license}`}
                      onClick={() => {
                        setUrl(p.url)
                        setName(p.name)
                        setTitle(p.title)
                        setReplaceSystem(false)
                      }}
                    >
                      {p.label} <span className="muted">{p.license}</span>
                    </button>
                  )
                })}
              </div>
            </div>
            <Field label={t('warp.geo_url')}>
              <input className="input" required value={url} onChange={(e) => setUrl(e.target.value)} placeholder={t('warp.geo_url_placeholder')} autoFocus />
            </Field>
            <div className="grid2">
              <Field label={t('warp.geo_name')}>
                <input className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder={t('warp.geo_name_placeholder')} />
              </Field>
              <Field label={t('warp.geo_file_title')}>
                <input className="input" value={title} onChange={(e) => setTitle(e.target.value)} />
              </Field>
            </div>
            <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              <label className="row small" style={{ gap: 8, alignItems: 'center', cursor: 'pointer' }}>
                <Switch checked={autoUpdate} onChange={setAutoUpdate} />
                <span>{t('warp.geo_auto_update')}</span>
              </label>
              <label className="row small" style={{ gap: 8, alignItems: 'center', cursor: 'pointer' }}>
                <Switch checked={replaceSystem} onChange={setReplaceSystem} />
                <span>{t('warp.geo_replace_system')}</span>
              </label>
            </div>
          </form>
        </Modal>
      )}

      <GeoExplorerModal
        open={browseFile !== null}
        onClose={() => setBrowseFile(null)}
        initialTarget={browseFile ? { file: browseFile, code: '' } : null}
      />
    </>
  )
}
