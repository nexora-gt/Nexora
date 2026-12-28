import { t } from './i18n'
import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import { api, errorMessage } from './api'
import { useAuth } from './auth'
import {
  EmptyState,
  ErrorBanner,
  LoadingBlock,
  PageHeader,
  SuccessBanner,
  formatDate,
  timeAgo,
} from './components'

interface AdminStats {
  users: number
  publicRepositories: number
  privateRepositories: number
  issues: number
  openPullRequests: number
  mergedPullRequests: number
  pendingDeliveries: number
  deadDeliveries: number
  processedInbox: number
  activeRemoteGrants: number
}

interface RelayStatus {
  configured: boolean
  relayUrl: string
  tokenConfigured: boolean
  registrationTokenConfigured: boolean
  source: string
  updatedAt?: string
  updatedBy?: string
  instanceOrigin: string
  instanceName: string
}

interface AdminUser {
  id: string
  uri: string
  username: string
  displayName: string
  isAdmin: boolean
  disabled: boolean
  createdAt: string
}

interface InstanceBlock {
  id: string
  domain: string
  reason: string
  createdAt: string
  expiresAt?: string
}

interface AdminDelivery {
  id: string
  eventId: string
  eventType: string
  kind: string
  actor: string
  origin: string
  object: string
  visibility: string
  targetOrigin: string
  status: string
  attempts: number
  nextAttemptAt: string
  lastStatusCode?: number
  lastError?: string
  createdAt: string
  updatedAt: string
  deliveredAt?: string
}

interface AllowlistEntry {
  domain: string
  reason: string
  createdAt: string
}

interface AuditEntry {
  id: string
  actor: string
  action: string
  targetType: string
  targetId: string
  metadata: unknown
  ipAddress?: string
  createdAt: string
}

export function AdminPage() {
  const { actor, loading } = useAuth()
  const [stats, setStats] = useState<AdminStats | null>(null)
  const [users, setUsers] = useState<AdminUser[]>([])
  const [blocks, setBlocks] = useState<InstanceBlock[]>([])
  const [deliveries, setDeliveries] = useState<AdminDelivery[]>([])
  const [audit, setAudit] = useState<AuditEntry[]>([])
  const [deliveryFilter, setDeliveryFilter] = useState('all')
  const [pageLoading, setPageLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const [blockOrigin, setBlockOrigin] = useState('')
  const [blockReason, setBlockReason] = useState('')
  const [relay, setRelay] = useState<RelayStatus | null>(null)
  const [relayUrl, setRelayUrl] = useState('')
  const [relayRegistrationToken, setRelayRegistrationToken] = useState('')
  const [relayExistingToken, setRelayExistingToken] = useState('')
  const [relayBusy, setRelayBusy] = useState(false)
  const [allowlist, setAllowlist] = useState<AllowlistEntry[]>([])
  const [allowDomain, setAllowDomain] = useState('')
  const [allowReason, setAllowReason] = useState('')
  const [auditAction, setAuditAction] = useState('')
  const [instanceName, setInstanceName] = useState('')
  const [registrationEnabled, setRegistrationEnabled] = useState(true)
  const [settingsBusy, setSettingsBusy] = useState(false)

  const loadAll = useCallback(async () => {
    if (!actor?.isAdmin) {
      setPageLoading(false)
      return
    }
    setPageLoading(true)
    setError(null)
    try {
      const deliveryQuery = deliveryFilter === 'all' ? '' : `?status=${encodeURIComponent(deliveryFilter)}`
      const auditQuery = auditAction.trim() ? `&action=${encodeURIComponent(auditAction.trim())}` : ''
      const [statsData, usersData, blocksData, allowData, deliveriesData, auditData, relayData, settingsData] = await Promise.all([
        api.get<AdminStats>('/api/v1/admin/stats'),
        api.get<{ users: AdminUser[] }>('/api/v1/admin/users'),
        api.get<{ blocks: InstanceBlock[] }>('/api/v1/admin/instance-blocks'),
        api.get<{ entries: AllowlistEntry[] }>('/api/v1/admin/instance-allowlist'),
        api.get<{ deliveries: AdminDelivery[] }>(`/api/v1/admin/deliveries${deliveryQuery}`),
        api.get<{ entries: AuditEntry[] }>(`/api/v1/admin/audit?limit=100${auditQuery}`),
        api.get<RelayStatus>('/api/v1/admin/relay'),
        api.get<{ instanceName: string; registrationEnabled: boolean }>('/api/v1/admin/settings'),
      ])
      setStats(statsData)
      setUsers(usersData.users || [])
      setBlocks(blocksData.blocks || [])
      setAllowlist(allowData.entries || [])
      setDeliveries(deliveriesData.deliveries || [])
      setAudit(auditData.entries || [])
      setRelay(relayData)
      setRelayUrl((current) => current.trim() || relayData.relayUrl || '')
      setInstanceName(settingsData.instanceName || '')
      setRegistrationEnabled(Boolean(settingsData.registrationEnabled))
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setPageLoading(false)
    }
  }, [actor, deliveryFilter, auditAction])

  useEffect(() => {
    if (!loading) void loadAll()
  }, [loading, loadAll])

  if (loading || pageLoading) return <LoadingBlock />
  if (!actor?.isAdmin) {
    return (
      <EmptyState title={t("Instance administrator access required")}>
        <p className="muted">{t("Only the local instance administrator can view this page.")}</p>
        <Link to="/" className="btn">{t("Back home")} </Link>
      </EmptyState>
    )
  }

  async function updateUser(username: string, patch: { isAdmin?: boolean; disabled?: boolean }) {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.patch(`/api/v1/admin/users/${encodeURIComponent(username)}`, patch)
      setMessage(t('Updated {username}.', { username }))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function rotateInstanceKey() {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      const result = await api.post<{ keyId: string }>('/api/v1/admin/keys/instance/rotate')
      setMessage(t('Instance key rotated. Active key: {keyId}', { keyId: result.keyId }))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function rotateMasterKey() {
    if (!window.confirm(t("Rotate the master key now? Stored keys are re-encrypted online and old keys stay in the keyring."))) {
      return
    }
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      const result = await api.post<{ keyId: string; reencrypted: number; backupPath?: string }>(
        '/api/v1/admin/keys/master/rotate',
      )
      setMessage(
        t('Master key rotated online to {keyId}; re-encrypted {count} stored keys.', {
          keyId: result.keyId,
          count: result.reencrypted,
        }),
      )
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function cleanupPrivateCache() {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      const result = await api.post<{ purgedEvents: number }>('/api/v1/admin/federation/cleanup')
      setMessage(t('Private cache cleanup completed: {count} events purged.', { count: result.purgedEvents }))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function registerRelay(event: FormEvent) {
    event.preventDefault()
    setRelayBusy(true)
    setError(null)
    setMessage(null)
    try {
      const data = await api.post<RelayStatus>('/api/v1/admin/relay/register', {
        relayUrl: relayUrl.trim(),
        registrationToken: relayRegistrationToken.trim(),
      })
      setRelay(data)
      setRelayRegistrationToken('')
      setMessage(t('Relay connected.'))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setRelayBusy(false)
    }
  }

  async function configureRelayToken(event: FormEvent) {
    event.preventDefault()
    setRelayBusy(true)
    setError(null)
    setMessage(null)
    try {
      const data = await api.put<RelayStatus>('/api/v1/admin/relay', {
        relayUrl: relayUrl.trim(),
        token: relayExistingToken.trim(),
      })
      setRelay(data)
      setRelayExistingToken('')
      setMessage(t('Relay token saved.'))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setRelayBusy(false)
    }
  }

  async function rotateRelayToken() {
    if (!window.confirm(t('Rotate the relay instance token now? The old token stops working immediately.'))) return
    setRelayBusy(true)
    setError(null)
    setMessage(null)
    try {
      const data = await api.post<RelayStatus>('/api/v1/admin/relay/rotate-token', {})
      setRelay(data)
      setMessage(t('Relay token rotated.'))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setRelayBusy(false)
    }
  }

  async function disconnectRelay() {
    if (!window.confirm(t('Disconnect from the relay?'))) return
    setRelayBusy(true)
    setError(null)
    setMessage(null)
    try {
      const data = await api.delete<RelayStatus>('/api/v1/admin/relay')
      setRelay(data)
      setMessage(t('Relay disconnected.'))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setRelayBusy(false)
    }
  }

  async function addBlock(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post('/api/v1/admin/instance-blocks', { origin: blockOrigin.trim(), reason: blockReason.trim() })
      setBlockOrigin('')
      setBlockReason('')
      setMessage(t("Instance blocked."))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function saveInstanceSettings(event: FormEvent) {
    event.preventDefault()
    setSettingsBusy(true)
    setError(null)
    setMessage(null)
    try {
      const data = await api.patch<{ instanceName: string; registrationEnabled: boolean }>('/api/v1/admin/settings', {
        instanceName: instanceName.trim(),
        registrationEnabled,
      })
      setInstanceName(data.instanceName)
      setRegistrationEnabled(Boolean(data.registrationEnabled))
      setMessage(t("Instance settings saved."))
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setSettingsBusy(false)
    }
  }

  async function addAllowlist(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post('/api/v1/admin/instance-allowlist', { domain: allowDomain.trim(), reason: allowReason.trim() })
      setAllowDomain('')
      setAllowReason('')
      setMessage(t("Instance added to allowlist."))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function removeAllowlist(domain: string) {
    setBusy(true)
    setError(null)
    try {
      await api.delete(`/api/v1/admin/instance-allowlist/${encodeURIComponent(domain)}`)
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function removeBlock(domain: string) {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.delete(`/api/v1/admin/instance-blocks/${encodeURIComponent(domain)}`)
      setMessage(t('Instance {domain} unblocked.', { domain }))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function retryDelivery(id: string) {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post(`/api/v1/admin/deliveries/${id}/retry`)
      setMessage(t("Delivery queued for retry."))
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div>
      <PageHeader
        title={t("Instance administration")}
        subtitle={t("Users, federation blocks, delivery queue, audit logs, and instance key operations.")}
      />
      <ErrorBanner message={error} />
      <SuccessBanner message={message} />

      {stats ? (
        <div className="stat-grid">
          <div className="card stat-card"><span className="stat-value">{stats.users}</span><span className="stat-label">{t("Local users")}</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.publicRepositories}</span><span className="stat-label">{t("Public repositories")}</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.privateRepositories}</span><span className="stat-label">{t("Private repositories")}</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.issues}</span><span className="stat-label">{t("Issues")}</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.openPullRequests}</span><span className="stat-label">{t("Open PRs")}</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.mergedPullRequests}</span><span className="stat-label">{t("Merged PRs")}</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.pendingDeliveries}</span><span className="stat-label">{t("Pending deliveries")}</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.deadDeliveries}</span><span className="stat-label">{t("Dead deliveries")}</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.processedInbox}</span><span className="stat-label">{t("Processed inbox events")}</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.activeRemoteGrants}</span><span className="stat-label">{t("Active remote grants")}</span></div>
        </div>
      ) : null}

      <section className="card form-card">
        <h2>{t("Instance operations")}</h2>
        <div className="button-row">
          <button type="button" className="btn" onClick={rotateInstanceKey} disabled={busy}>{t("Rotate instance signing key")} </button>
          <button type="button" className="btn" onClick={rotateMasterKey} disabled={busy}>{t("Rotate master key online")} </button>
          <button type="button" className="btn" onClick={cleanupPrivateCache} disabled={busy}>{t("Purge expired private cache")} </button>
        </div>
        <p className="muted small">{t("Actor key rotation is available on each user's own account endpoint and will be exposed in account settings in a later UI pass.")} </p>
      </section>

      <section className="card form-card">
        <h2>{t("Relay")}</h2>
        <p className="muted small">{t("Connect this instance to a Nexora relay to exchange federation traffic without exposing inbound ports.")}</p>
        {relay ? (
          <dl className="meta-list compact">
            <div>
              <dt>{t("Status")}</dt>
              <dd>
                <span className={relay.configured ? 'badge badge-state-open' : 'badge'}>
                  {relay.configured ? t('Configured') : t('Not configured')}
                </span>{' '}
                {relay.configured ? (
                  <span className={relay.tokenConfigured ? 'badge badge-state-open' : 'badge'}>
                    {relay.tokenConfigured ? t('Token configured') : t('Token missing')}
                  </span>
                ) : null}
              </dd>
            </div>
            {relay.relayUrl ? (
              <div>
                <dt>{t("Relay URL")}</dt>
                <dd className="mono-wrap">{relay.relayUrl}</dd>
              </div>
            ) : null}
            <div>
              <dt>{t("Source")}</dt>
              <dd>{relay.source === 'database' ? t('Source: database') : relay.source === 'config' ? t('Source: config') : '—'}</dd>
            </div>
            {relay.updatedAt ? (
              <div>
                <dt>{t("Updated")}</dt>
                <dd>{t('Updated: {time} by {actor}', { time: formatDate(relay.updatedAt), actor: relay.updatedBy || '—' })}</dd>
              </div>
            ) : null}
          </dl>
        ) : null}
        {relay?.registrationTokenConfigured ? (
          <p className="muted small">{t("Registration token configured in config")}</p>
        ) : null}
        <form className="form-stack" onSubmit={registerRelay}>
          <div className="form-grid">
            <label>
              <span>{t("Relay URL")}</span>
              <input
                value={relayUrl}
                onChange={(e) => setRelayUrl(e.target.value)}
                placeholder="https://relay.example"
                required
              />
            </label>
            <label>
              <span>{t("Registration token (relay registration_token)")}</span>
              <input
                type="password"
                value={relayRegistrationToken}
                onChange={(e) => setRelayRegistrationToken(e.target.value)}
                placeholder="shared registration token"
                autoComplete="off"
              />
            </label>
          </div>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={relayBusy}>{relayBusy ? t('Registering…') : t('Register and connect')}</button>
          </div>
        </form>
        <form className="inline-form" onSubmit={configureRelayToken}>
          <input
            type="password"
            value={relayExistingToken}
            onChange={(e) => setRelayExistingToken(e.target.value)}
            placeholder={t("Instance token (existing)")}
            aria-label={t("Instance token (existing)")}
            required
          />
          <button type="submit" className="btn" disabled={relayBusy}>{t("Use token and connect")}</button>
        </form>
        <div className="button-row">
          {relay?.configured ? (
            <>
              <button type="button" className="btn" onClick={() => void rotateRelayToken()} disabled={relayBusy}>
                {t("Rotate relay token")}
              </button>
              <button type="button" className="btn btn-danger" onClick={() => void disconnectRelay()} disabled={relayBusy}>
                {t("Disconnect relay")}
              </button>
            </>
          ) : null}
        </div>
        <p className="muted small">{t("The instance token is encrypted at rest. Registration token is only used for the initial registration request.")}</p>
      </section>

      <section className="card form-card">
        <h2>{t("Instance blocks")}</h2>
        <form className="inline-form" onSubmit={addBlock}>
          <input
            value={blockOrigin}
            onChange={(e) => setBlockOrigin(e.target.value)}
            placeholder="https://bad.example"
            required
          />
          <input value={blockReason} onChange={(e) => setBlockReason(e.target.value)} placeholder={t("Reason (optional)")} />
          <button type="submit" className="btn btn-primary" disabled={busy}>{t("Block instance")} </button>
        </form>
        {blocks.length === 0 ? (
          <p className="muted">{t("No blocked instances.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>{t("Domain")}</th><th>{t("Reason")}</th><th>{t("Blocked")}</th><th /></tr>
              </thead>
              <tbody>
                {blocks.map((block) => (
                  <tr key={block.id}>
                    <td className="mono-wrap">{block.domain}</td>
                    <td>{block.reason || '—'}</td>
                    <td>{formatDate(block.createdAt)}</td>
                    <td>
                      <button type="button" className="btn btn-small btn-danger" onClick={() => removeBlock(block.domain)} disabled={busy}>{t("Unblock")} </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card">
        <h2>{t("Instance settings")}</h2>
        <form className="form-stack" onSubmit={saveInstanceSettings}>
          <label>
            <span>{t("Instance name")}</span>
            <input value={instanceName} onChange={(e) => setInstanceName(e.target.value)} maxLength={100} required />
          </label>
          <label className="checkbox-row">
            <input type="checkbox" checked={registrationEnabled} onChange={(e) => setRegistrationEnabled(e.target.checked)} />
            <span>{t("Allow new user registration")}</span>
          </label>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={settingsBusy}>
              {settingsBusy ? t("Saving…") : t("Save instance settings")}
            </button>
          </div>
        </form>
      </section>

      <section className="card form-card">
        <h2>{t("Instance allowlist")}</h2>
        <p className="muted small">{t("When the allowlist is non-empty, only listed instances may deliver federation requests.")}</p>
        <form className="inline-form" onSubmit={addAllowlist}>
          <input value={allowDomain} onChange={(e) => setAllowDomain(e.target.value)} placeholder="trusted.example" required />
          <input value={allowReason} onChange={(e) => setAllowReason(e.target.value)} placeholder={t("Reason (optional)")} />
          <button type="submit" className="btn btn-primary" disabled={busy}>{t("Allow instance")} </button>
        </form>
        {allowlist.length === 0 ? (
          <p className="muted">{t("No allowlist entries. All non-blocked instances are accepted.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>{t("Domain")}</th><th>{t("Reason")}</th><th>{t("Added")}</th><th /></tr>
              </thead>
              <tbody>
                {allowlist.map((entry) => (
                  <tr key={entry.domain}>
                    <td className="mono-wrap">{entry.domain}</td>
                    <td>{entry.reason || '—'}</td>
                    <td>{formatDate(entry.createdAt)}</td>
                    <td>
                      <button type="button" className="btn btn-small btn-danger" onClick={() => void removeAllowlist(entry.domain)} disabled={busy}>{t("Remove")} </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card">
        <div className="section-head">
          <h2>{t("Federation delivery queue")}</h2>
          <select value={deliveryFilter} onChange={(e) => setDeliveryFilter(e.target.value)} aria-label={t("Delivery status filter")}>
            <option value="all">{t("all")}</option>
            <option value="pending">{t("pending")}</option>
            <option value="failed">{t("failed")}</option>
            <option value="delivered">{t("delivered")}</option>
            <option value="dead">{t("dead")}</option>
          </select>
        </div>
        {deliveries.length === 0 ? (
          <p className="muted">{t("No deliveries match this filter.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>{t("Event")}</th><th>{t("Target")}</th><th>{t("Status")}</th><th>{t("Attempts")}</th><th>{t("Error")}</th><th>{t("Updated")}</th><th /></tr>
              </thead>
              <tbody>
                {deliveries.map((delivery) => (
                  <tr key={delivery.id}>
                    <td>
                      <span className="badge badge-state-merged">{delivery.eventType}</span>
                      <div className="muted small mono-wrap">{delivery.object}</div>
                    </td>
                    <td className="mono-wrap">{delivery.targetOrigin}</td>
                    <td>{t(delivery.status)}</td>
                    <td>{delivery.attempts}</td>
                    <td className="muted small">{delivery.lastError || '—'}</td>
                    <td>{timeAgo(delivery.updatedAt)}</td>
                    <td>
                      {delivery.status === 'dead' || delivery.status === 'failed' ? (
                        <button type="button" className="btn btn-small" onClick={() => retryDelivery(delivery.id)} disabled={busy}>{t("Retry")} </button>
                      ) : null}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card">
        <h2>{t("Local users")}</h2>
        <div className="table-wrap">
          <table className="data-table">
            <thead>
              <tr><th>{t("Username")}</th><th>{t("Display name")}</th><th>{t("Role")}</th><th>{t("Status")}</th><th>{t("URI")}</th><th>{t("Created")}</th><th /></tr>
            </thead>
            <tbody>
              {users.map((user) => (
                <tr key={user.id}>
                  <td><Link to={`/users/${user.username}`}>{user.username}</Link></td>
                  <td>{user.displayName || '—'}</td>
                  <td>{user.isAdmin ? t("admin") : t("member")}</td>
                  <td>{user.disabled ? t('disabled') : t('active')}</td>
                  <td className="mono-wrap">{user.uri}</td>
                  <td>{formatDate(user.createdAt)}</td>
                  <td>
                    {user.id !== actor.id ? (
                      <div className="button-row">
                        <button
                          type="button"
                          className="btn btn-small"
                          disabled={busy}
                          onClick={() => void updateUser(user.username, { isAdmin: !user.isAdmin })}
                        >
                          {user.isAdmin ? t("Demote") : t("Promote")}
                        </button>
                        <button
                          type="button"
                          className="btn btn-small btn-danger"
                          disabled={busy}
                          onClick={() => void updateUser(user.username, { disabled: !user.disabled })}
                        >
                          {user.disabled ? t("Enable") : t("Disable")}
                        </button>
                      </div>
                    ) : (
                      <span className="muted small">{t("you")}</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      <section className="card form-card">
        <div className="section-head">
          <h2>{t("Audit log")}</h2>
          <form
            className="inline-form"
            onSubmit={(event) => {
              event.preventDefault()
              void loadAll()
            }}
          >
            <input
              value={auditAction}
              onChange={(e) => setAuditAction(e.target.value)}
              placeholder={t("Filter by action (e.g. repository.delete)")}
              aria-label={t("Filter by action")}
            />
            <button type="submit" className="btn btn-small">{t("Filter")} </button>
          </form>
        </div>
        {audit.length === 0 ? (
          <p className="muted">{t("No audit entries yet.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>{t("When")}</th><th>{t("Actor")}</th><th>{t("Action")}</th><th>{t("Target")}</th><th>{t("Metadata")}</th></tr>
              </thead>
              <tbody>
                {audit.map((entry) => (
                  <tr key={entry.id}>
                    <td>{formatDate(entry.createdAt)}</td>
                    <td className="mono-wrap">{entry.actor || '—'}</td>
                    <td>{entry.action}</td>
                    <td className="mono-wrap">
                      {entry.targetType ? `${entry.targetType}: ${entry.targetId}` : '—'}
                    </td>
                    <td>
                      {entry.metadata && typeof entry.metadata === 'object' && Object.keys(entry.metadata as object).length > 0 ? (
                        <details>
                          <summary>{t("JSON")}</summary>
                          <pre className="code-block">{JSON.stringify(entry.metadata, null, 2)}</pre>
                        </details>
                      ) : (
                        '—'
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  )
}
