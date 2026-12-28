import { t } from './i18n'
import { useEffect, useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import { api, errorMessage } from './api'
import { useAuth } from './auth'
import {
  ActorLink,
  EmptyState,
  ErrorBanner,
  LoadingBlock,
  PageHeader,
  SuccessBanner,
  formatDate,
} from './components'

interface FederationEvent {
  id: string
  eventId: string
  kind: string
  type: string
  actor: string
  origin: string
  object: string
  visibility: string
  event: {
    payload?: unknown
    [key: string]: unknown
  } | null
  receivedAt: string
  processedAt?: string
}

const activityTypes = [
  'issue.create',
  'issue.comment',
  'issue.update',
  'issue.close',
  'issue.reopen',
  'issue.delete',
  'pull_request.create',
  'pull_request.update',
  'pull_request.review',
  'pull_request.close',
  'pull_request.reopen',
  'pull_request.comment',
  'pull_request.merge',
  'repository.follow',
  'repository.unfollow',
]

export function FederationPage() {
  const { actor, loading, instance } = useAuth()
  const [events, setEvents] = useState<FederationEvent[]>([])
  const [loadingEvents, setLoadingEvents] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [reloadKey, setReloadKey] = useState(0)

  const [resolveURI, setResolveURI] = useState('')
  const [resolved, setResolved] = useState<unknown>(null)
  const [resolveError, setResolveError] = useState<string | null>(null)
  const [resolveBusy, setResolveBusy] = useState(false)

  const [activityType, setActivityType] = useState('issue.comment')
  const [activityObject, setActivityObject] = useState('')
  const [activityPayload, setActivityPayload] = useState('{\n  \n}')
  const [activityError, setActivityError] = useState<string | null>(null)
  const [activityResult, setActivityResult] = useState<string | null>(null)
  const [activityBusy, setActivityBusy] = useState(false)

  useEffect(() => {
    if (loading) return
    if (!actor) {
      setLoadingEvents(false)
      return
    }
    setLoadingEvents(true)
    api
      .get<{ events: FederationEvent[] }>('/api/v1/federation/events?limit=100')
      .then((data) => {
        setEvents(data.events || [])
        setError(null)
      })
      .catch((err) => setError(errorMessage(err)))
      .finally(() => setLoadingEvents(false))
  }, [actor, loading, reloadKey])

  if (loading || loadingEvents) return <LoadingBlock />
  if (!actor) {
    return (
      <EmptyState title={t("Sign in required")}>
        <p className="muted">{t("Sign in to inspect federation events and interact with remote instances.")}</p>
        <Link to="/login" className="btn btn-primary">{t("Sign in")} </Link>
      </EmptyState>
    )
  }

  async function resolveDocument(event: FormEvent) {
    event.preventDefault()
    setResolveBusy(true)
    setResolveError(null)
    setResolved(null)
    try {
      const doc = await api.get<unknown>(`/api/v1/federation/resolve?uri=${encodeURIComponent(resolveURI.trim())}`)
      setResolved(doc)
    } catch (err) {
      setResolveError(errorMessage(err))
    } finally {
      setResolveBusy(false)
    }
  }

  async function sendActivity(event: FormEvent) {
    event.preventDefault()
    setActivityBusy(true)
    setActivityError(null)
    setActivityResult(null)
    try {
      let payload: unknown
      try {
        payload = JSON.parse(activityPayload || '{}')
      } catch {
        setActivityError(t("Payload must be valid JSON."))
        return
      }
      if (payload === null || typeof payload !== 'object' || Array.isArray(payload)) {
        setActivityError(t("Payload must be a JSON object."))
        return
      }
      const result = await api.post<{ eventId: string; type: string; object: string; to: string[] }>(
        '/api/v1/federation/activities',
        {
          type: activityType,
          object: activityObject.trim(),
          payload,
        },
      )
      setActivityResult(t('Queued {type} as {eventId} → {to}', { type: result.type, eventId: result.eventId, to: result.to.join(', ') }))
      setReloadKey((v) => v + 1)
    } catch (err) {
      setActivityError(errorMessage(err))
    } finally {
      setActivityBusy(false)
    }
  }

  return (
    <div>
      <PageHeader
        title={t("Federation")}
        subtitle={t("Resolve remote public resources, send signed NP/1 activities, and inspect received events.")}
      />
      {instance?.relayEnabled ? (
        <p className="muted">{t("Relay transport enabled via")} <code>{instance.relayUrl}</code>{t(". Federation requests try the relay first and fall back to direct HTTPS; NP/1 signatures are still verified end-to-end.")} </p>
      ) : null}

      <div className="form-grid">
        <section className="card form-card">
          <h2>{t("Resolve remote resource")}</h2>
          <p className="muted">{t("Fetch a public remote Actor (")}<code>/users/name</code>{t(") or Repository (")}<code>/owner/repo</code>{t(") document through the SSRF-safe federation client.")} </p>
          <ErrorBanner message={resolveError} />
          <form className="inline-form" onSubmit={resolveDocument}>
            <input
              value={resolveURI}
              onChange={(e) => setResolveURI(e.target.value)}
              placeholder="https://other.example/alice/project"
              required
            />
            <button type="submit" className="btn btn-primary" disabled={resolveBusy}>
              {resolveBusy ? t("Fetching…") : t("Resolve")}
            </button>
          </form>
          {resolved !== null ? (
            <pre className="code-block federation-resolved">{JSON.stringify(resolved, null, 2)}</pre>
          ) : null}
        </section>

        <section className="card form-card">
          <h2>{t("Send federated activity")}</h2>
          <p className="muted">{t("Create an actor-signed activity for a remote object URI. The owning instance validates the activity and emits the authoritative event.")} </p>
          <ErrorBanner message={activityError} />
          <SuccessBanner message={activityResult} />
          <form className="form-stack" onSubmit={sendActivity}>
            <div className="form-grid">
              <label>
                <span>{t("Activity type")}</span>
                <select value={activityType} onChange={(e) => setActivityType(e.target.value)}>
                  {activityTypes.map((type) => (
                    <option key={type} value={type}>
                      {type}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                <span>{t("Object URI")}</span>
                <input
                  value={activityObject}
                  onChange={(e) => setActivityObject(e.target.value)}
                  placeholder="https://other.example/owner/repo/issues/1 or /owner/repo"
                  required
                />
              </label>
            </div>
            <label>
              <span>{t("Payload (JSON object)")}</span>
              <textarea
                value={activityPayload}
                onChange={(e) => setActivityPayload(e.target.value)}
                rows={5}
                spellCheck={false}
              />
            </label>
            <div className="form-actions">
              <button type="submit" className="btn btn-primary" disabled={activityBusy}>
                {activityBusy ? t("Sending…") : t("Send activity")}
              </button>
            </div>
          </form>
        </section>
      </div>

      <h2>{t("Received events")}</h2>
      <ErrorBanner message={error} />
      {events.length === 0 ? (
        <EmptyState title={t("No federated events yet")}>
          <p className="muted">{t("When a remote instance delivers an accepted event (public, or private for a granted repository), it will appear here.")} </p>
        </EmptyState>
      ) : (
        <div className="card">
          {events.map((event) => (
            <article className="list-row federation-row" key={event.id}>
              <div className="list-row-main">
                <div className="federation-head">
                  <span className="badge badge-state-merged">{event.type}</span>
                  <span className={`badge badge-${event.visibility === 'private' ? 'private' : 'public'}`}>
                    {t(event.visibility)}
                  </span>
                  <span className="instance-pill">{event.origin}</span>
                  <span className="muted small">{formatDate(event.receivedAt)}</span>
                </div>
                <div className="federation-object mono-wrap">{event.object}</div>
                <div className="muted small">{t("actor:")} <ActorLink uri={event.actor} />
                </div>
                {event.event?.payload !== undefined ? (
                  <details className="federation-payload">
                    <summary>{t("Payload")}</summary>
                    <pre className="code-block">{JSON.stringify(event.event.payload, null, 2)}</pre>
                  </details>
                ) : null}
              </div>
            </article>
          ))}
        </div>
      )}
    </div>
  )
}
