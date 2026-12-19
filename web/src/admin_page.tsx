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

  const loadAll = useCallback(async () => {
    if (!actor?.isAdmin) {
      setPageLoading(false)
      return
    }
    setPageLoading(true)
    setError(null)
    try {
      const deliveryQuery = deliveryFilter === 'all' ? '' : `?status=${encodeURIComponent(deliveryFilter)}`
      const [statsData, usersData, blocksData, deliveriesData, auditData] = await Promise.all([
        api.get<AdminStats>('/api/v1/admin/stats'),
        api.get<{ users: AdminUser[] }>('/api/v1/admin/users'),
        api.get<{ blocks: InstanceBlock[] }>('/api/v1/admin/instance-blocks'),
        api.get<{ deliveries: AdminDelivery[] }>(`/api/v1/admin/deliveries${deliveryQuery}`),
        api.get<{ entries: AuditEntry[] }>('/api/v1/admin/audit?limit=100'),
      ])
      setStats(statsData)
      setUsers(usersData.users || [])
      setBlocks(blocksData.blocks || [])
      setDeliveries(deliveriesData.deliveries || [])
      setAudit(auditData.entries || [])
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setPageLoading(false)
    }
  }, [actor, deliveryFilter])

  useEffect(() => {
    if (!loading) void loadAll()
  }, [loading, loadAll])

  if (loading || pageLoading) return <LoadingBlock />
  if (!actor?.isAdmin) {
    return (
      <EmptyState title="Instance administrator access required">
        <p className="muted">Only the local instance administrator can view this page.</p>
        <Link to="/" className="btn">
          Back home
        </Link>
      </EmptyState>
    )
  }

  async function updateUser(username: string, patch: { isAdmin?: boolean; disabled?: boolean }) {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.patch(`/api/v1/admin/users/${encodeURIComponent(username)}`, patch)
      setMessage(`Updated ${username}.`)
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
      setMessage(`Instance key rotated. Active key: ${result.keyId}`)
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function rotateMasterKey() {
    if (!window.confirm('Rotate the master key now? Stored keys are re-encrypted online and old keys stay in the keyring.')) {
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
        `Master key rotated online to ${result.keyId}; re-encrypted ${result.reencrypted} stored keys.`,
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
      setMessage(`Private cache cleanup completed: ${result.purgedEvents} events purged.`)
      await loadAll()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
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
      setMessage('Instance blocked.')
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
      setMessage(`Instance ${domain} unblocked.`)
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
      setMessage('Delivery queued for retry.')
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
        title="Instance administration"
        subtitle="Users, federation blocks, delivery queue, audit logs, and instance key operations."
      />
      <ErrorBanner message={error} />
      <SuccessBanner message={message} />

      {stats ? (
        <div className="stat-grid">
          <div className="card stat-card"><span className="stat-value">{stats.users}</span><span className="stat-label">Local users</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.publicRepositories}</span><span className="stat-label">Public repositories</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.privateRepositories}</span><span className="stat-label">Private repositories</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.issues}</span><span className="stat-label">Issues</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.openPullRequests}</span><span className="stat-label">Open PRs</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.mergedPullRequests}</span><span className="stat-label">Merged PRs</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.pendingDeliveries}</span><span className="stat-label">Pending deliveries</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.deadDeliveries}</span><span className="stat-label">Dead deliveries</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.processedInbox}</span><span className="stat-label">Processed inbox events</span></div>
          <div className="card stat-card"><span className="stat-value">{stats.activeRemoteGrants}</span><span className="stat-label">Active remote grants</span></div>
        </div>
      ) : null}

      <section className="card form-card">
        <h2>Instance operations</h2>
        <div className="button-row">
          <button type="button" className="btn" onClick={rotateInstanceKey} disabled={busy}>
            Rotate instance signing key
          </button>
          <button type="button" className="btn" onClick={rotateMasterKey} disabled={busy}>
            Rotate master key online
          </button>
          <button type="button" className="btn" onClick={cleanupPrivateCache} disabled={busy}>
            Purge expired private cache
          </button>
        </div>
        <p className="muted small">
          Actor key rotation is available on each user's own account endpoint and will be exposed in account settings
          in a later UI pass.
        </p>
      </section>

      <section className="card form-card">
        <h2>Instance blocks</h2>
        <form className="inline-form" onSubmit={addBlock}>
          <input
            value={blockOrigin}
            onChange={(e) => setBlockOrigin(e.target.value)}
            placeholder="https://bad.example"
            required
          />
          <input value={blockReason} onChange={(e) => setBlockReason(e.target.value)} placeholder="Reason (optional)" />
          <button type="submit" className="btn btn-primary" disabled={busy}>
            Block instance
          </button>
        </form>
        {blocks.length === 0 ? (
          <p className="muted">No blocked instances.</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>Domain</th><th>Reason</th><th>Blocked</th><th /></tr>
              </thead>
              <tbody>
                {blocks.map((block) => (
                  <tr key={block.id}>
                    <td className="mono-wrap">{block.domain}</td>
                    <td>{block.reason || '—'}</td>
                    <td>{formatDate(block.createdAt)}</td>
                    <td>
                      <button type="button" className="btn btn-small btn-danger" onClick={() => removeBlock(block.domain)} disabled={busy}>
                        Unblock
                      </button>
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
          <h2>Federation delivery queue</h2>
          <select value={deliveryFilter} onChange={(e) => setDeliveryFilter(e.target.value)} aria-label="Delivery status filter">
            <option value="all">all</option>
            <option value="pending">pending</option>
            <option value="failed">failed</option>
            <option value="delivered">delivered</option>
            <option value="dead">dead</option>
          </select>
        </div>
        {deliveries.length === 0 ? (
          <p className="muted">No deliveries match this filter.</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>Event</th><th>Target</th><th>Status</th><th>Attempts</th><th>Error</th><th>Updated</th><th /></tr>
              </thead>
              <tbody>
                {deliveries.map((delivery) => (
                  <tr key={delivery.id}>
                    <td>
                      <span className="badge badge-state-merged">{delivery.eventType}</span>
                      <div className="muted small mono-wrap">{delivery.object}</div>
                    </td>
                    <td className="mono-wrap">{delivery.targetOrigin}</td>
                    <td>{delivery.status}</td>
                    <td>{delivery.attempts}</td>
                    <td className="muted small">{delivery.lastError || '—'}</td>
                    <td>{timeAgo(delivery.updatedAt)}</td>
                    <td>
                      {delivery.status === 'dead' || delivery.status === 'failed' ? (
                        <button type="button" className="btn btn-small" onClick={() => retryDelivery(delivery.id)} disabled={busy}>
                          Retry
                        </button>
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
        <h2>Local users</h2>
        <div className="table-wrap">
          <table className="data-table">
            <thead>
              <tr><th>Username</th><th>Display name</th><th>Role</th><th>Status</th><th>URI</th><th>Created</th><th /></tr>
            </thead>
            <tbody>
              {users.map((user) => (
                <tr key={user.id}>
                  <td><Link to={`/users/${user.username}`}>{user.username}</Link></td>
                  <td>{user.displayName || '—'}</td>
                  <td>{user.isAdmin ? 'admin' : 'member'}</td>
                  <td>{user.disabled ? 'disabled' : 'active'}</td>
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
                          {user.isAdmin ? 'Demote' : 'Promote'}
                        </button>
                        <button
                          type="button"
                          className="btn btn-small btn-danger"
                          disabled={busy}
                          onClick={() => void updateUser(user.username, { disabled: !user.disabled })}
                        >
                          {user.disabled ? 'Enable' : 'Disable'}
                        </button>
                      </div>
                    ) : (
                      <span className="muted small">you</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      <section className="card form-card">
        <h2>Audit log</h2>
        {audit.length === 0 ? (
          <p className="muted">No audit entries yet.</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>When</th><th>Actor</th><th>Action</th><th>Target</th><th>Metadata</th></tr>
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
                          <summary>JSON</summary>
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
