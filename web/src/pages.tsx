import { t } from './i18n'
import { useCallback, useEffect, useState, type FormEvent, type MouseEvent } from 'react'
import { Link, Navigate, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { api, errorMessage } from './api'
import { useAuth } from './auth'
import { createPasskeyCredential, passkeysSupported } from './passkey'
import {
  ActorLink,
  Avatar,
  CopyButton,
  EmptyState,
  ErrorBanner,
  LoadingBlock,
  PageHeader,
  RepoCard,
  SuccessBanner,
  TextBlock,
  formatDate,
  timeAgo,
} from './components'
import type { APIToken, Actor, GlobalCodeSearchResult, InstanceInfo, Notification, Repository, SearchIssueItem, SearchUserItem, SessionInfo } from './types'

export function HomePage() {
  const { actor, loading, instance } = useAuth()
  if (loading) {
    return <LoadingBlock />
  }
  if (!actor) {
    return <LandingPage instance={instance} />
  }
  return <DashboardPage />
}

function LandingPage({ instance }: { instance: InstanceInfo | null }) {
  return (
    <div className="landing">
      <section className="hero">
        <div className="hero-kicker">
          <span className="status-dot" />
          {instance ? `${instance.name} · ${instance.domain}` : t("Federated Git forge")}
        </div>
        <h1>{t("Code belongs to the people who")} <span className="gradient-text">{t("write it.")}</span>
        </h1>
        <p className="hero-lead">{t("Nexora is a lightweight, federated Git forge. Run your own instance, keep control of your repositories, and collaborate with other instances without handing anyone administrative power.")} </p>
        <div className="hero-actions">
          <Link to="/register" className="btn btn-primary">{t("Create an account")} </Link>
          <Link to="/explore" className="btn">{t("Explore repositories")} </Link>
        </div>
      </section>

      <section className="feature-grid" aria-label={t("Core principles")}>
        <article className="card feature-card">
          <span className="feature-index">01</span>
          <h2>{t("Decentralized")}</h2>
          <p>{t("No central server is required. Every account belongs to a home instance you choose.")}</p>
        </article>
        <article className="card feature-card">
          <span className="feature-index">02</span>
          <h2>{t("Federated")}</h2>
          <p>{t("Issues, reviews, and pull requests travel between instances with signed messages.")}</p>
        </article>
        <article className="card feature-card">
          <span className="feature-index">03</span>
          <h2>{t("Independent")}</h2>
          <p>{t("Federation never grants admin control. Local policies and ownership always win.")}</p>
        </article>
        <article className="card feature-card">
          <span className="feature-index">04</span>
          <h2>{t("Open protocol")}</h2>
          <p>{t("NP/1 is specified independently of this implementation, with schemas and conformance vectors.")}</p>
        </article>
      </section>

      <section className="card callout">
        <div>
          <h2>{t("Built to stay small")}</h2>
          <p className="muted">{t("One Go binary, PostgreSQL, and the Git CLI. No Redis, no message broker, no external queue. The delivery queue lives in the database.")} </p>
        </div>
        <Link to="/explore" className="btn">{t("See what is public")} </Link>
      </section>
    </div>
  )
}

export interface OrgMembership {
  organization: Actor
  role: string
}

function DashboardPage() {
  const { actor } = useAuth()
  const navigate = useNavigate()
  const [repos, setRepos] = useState<Repository[]>([])
  const [orgs, setOrgs] = useState<OrgMembership[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [showCreate, setShowCreate] = useState(false)
  const [showCreateOrg, setShowCreateOrg] = useState(false)

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const [repoData, orgData] = await Promise.all([
        api.get<{ repositories: Repository[] }>('/api/v1/dashboard/repositories'),
        api.get<{ organizations: OrgMembership[] }>('/api/v1/user/orgs'),
      ])
      setRepos(repoData.repositories || [])
      setOrgs(orgData.organizations || [])
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  return (
    <div>
      <PageHeader
        title={t('Welcome back, {name}', { name: actor?.displayName || actor?.username || '' })}
        subtitle={t("Your repositories and collaborations across this instance.")}
        actions={
          <>
            <button type="button" className="btn" onClick={() => setShowCreateOrg((v) => !v)}>
              {showCreateOrg ? t("Close") : t("New organization")}
            </button>
            <button type="button" className="btn btn-primary" onClick={() => setShowCreate((v) => !v)}>
              {showCreate ? t("Close") : t("New repository")}
            </button>
          </>
        }
      />

      {showCreateOrg ? (
        <CreateOrgForm
          onCreated={(org) => {
            setShowCreateOrg(false)
            navigate(`/orgs/${org.username}`)
          }}
          onCancel={() => setShowCreateOrg(false)}
        />
      ) : null}

      {showCreate && actor ? (
        <CreateRepoForm
          owner={actor}
          orgs={orgs}
          onCreated={(repo) => {
            setShowCreate(false)
            navigate(`/${repo.owner.username}/${repo.name}`)
          }}
          onCancel={() => setShowCreate(false)}
        />
      ) : null}

      {orgs.length > 0 ? (
        <section className="section">
          <h2>{t("Organizations")}</h2>
          <div className="repo-grid">
            {orgs.map(({ organization, role }) => (
              <article key={organization.id} className="card repo-card">
                <div className="repo-card-head">
                  <Link to={`/orgs/${organization.username}`} className="repo-card-title">
                    {organization.displayName || organization.username}
                  </Link>
                  <span className="badge">{role}</span>
                </div>
                <p className="muted">{organization.bio || 'Shared repository owner'}</p>
                <code>{organization.uri}</code>
              </article>
            ))}
          </div>
        </section>
      ) : null}

      <ErrorBanner message={error} />
      {loading ? (
        <LoadingBlock />
      ) : repos.length === 0 ? (
        <EmptyState title={t("No repositories yet")}>
          <p className="muted">{t("Create a repository to start pushing code.")}</p>
        </EmptyState>
      ) : (
        <div className="repo-grid">
          {repos.map((repo) => (
            <RepoCard key={repo.id} repo={repo} />
          ))}
        </div>
      )}
    </div>
  )
}

function CreateOrgForm({ onCreated, onCancel }: { onCreated: (org: Actor) => void; onCancel: () => void }) {
  const [slug, setSlug] = useState('')
  const [displayName, setDisplayName] = useState('')
  const [bio, setBio] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const data = await api.post<{ actor: Actor }>('/api/v1/orgs', { slug, displayName, bio })
      onCreated(data.actor)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="card form-card" onSubmit={submit}>
      <h2>{t("Create an organization")}</h2>
      <p className="muted">{t("Organizations can own repositories and delegate access to local members.")}</p>
      <ErrorBanner message={error} />
      <div className="form-grid">
        <label>
          <span>{t("Slug")}</span>
          <input
            value={slug}
            onChange={(e) => setSlug(e.target.value)}
            placeholder="acme"
            pattern="[a-z0-9][a-z0-9-]*"
            required
          />
        </label>
        <label>
          <span>{t("Display name")}</span>
          <input value={displayName} onChange={(e) => setDisplayName(e.target.value)} placeholder="Acme Labs" />
        </label>
      </div>
      <label>
        <span>{t("Description")}</span>
        <textarea value={bio} onChange={(e) => setBio(e.target.value)} rows={2} />
      </label>
      <div className="form-actions">
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? t("Creating…") : t("Create organization")}
        </button>
        <button type="button" className="btn" onClick={onCancel}>{t("Cancel")} </button>
      </div>
    </form>
  )
}

export function CreateRepoForm({
  owner,
  orgs = [],
  onCreated,
  onCancel,
}: {
  owner: Actor
  orgs?: OrgMembership[]
  onCreated: (repo: Repository) => void
  onCancel: () => void
}) {
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [visibility, setVisibility] = useState<'public' | 'private'>('public')
  const [defaultBranch, setDefaultBranch] = useState('main')
  const [ownerSlug, setOwnerSlug] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const selectedOwner = ownerSlug ? orgs.find((o) => o.organization.username === ownerSlug)?.organization || owner : owner

  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const repo = await api.post<Repository>('/api/v1/repositories', {
        name,
        description,
        visibility,
        defaultBranch,
        ...(ownerSlug ? { owner: ownerSlug } : {}),
      })
      onCreated(repo)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="card form-card" onSubmit={submit}>
      <h2>{t("Create a repository")}</h2>
      <p className="muted">{t("It will live at")} <code>{selectedOwner.domain}/{selectedOwner.username}/…</code>
      </p>
      <ErrorBanner message={error} />
      {orgs.length > 0 ? (
        <label>
          <span>{t("Owner")}</span>
          <select value={ownerSlug} onChange={(e) => setOwnerSlug(e.target.value)}>
            <option value="">{owner.displayName || owner.username} {t("(personal)")}</option>
            {orgs
              .filter((o) => o.role === 'owner' || o.role === 'admin')
              .map((o) => (
                <option key={o.organization.id} value={o.organization.username}>
                  {o.organization.displayName || o.organization.username} {t("(organization)")} </option>
              ))}
          </select>
        </label>
      ) : null}
      <div className="form-grid">
        <label>
          <span>{t("Name")}</span>
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="project"
            pattern="[a-z0-9][a-z0-9._-]*"
            required
          />
        </label>
        <label>
          <span>{t("Default branch")}</span>
          <input value={defaultBranch} onChange={(e) => setDefaultBranch(e.target.value)} required />
        </label>
      </div>
      <label>
        <span>{t("Description")}</span>
        <textarea
          value={description}
          onChange={(e) => setDescription(e.target.value)}
          rows={2}
          placeholder={t("What is this repository for?")}
        />
      </label>
      <label>
        <span>{t("Visibility")}</span>
        <select value={visibility} onChange={(e) => setVisibility(e.target.value as 'public' | 'private')}>
          <option value="public">{t("Public — anyone can view and clone")}</option>
          <option value="private">{t("Private — only members can access")}</option>
        </select>
      </label>
      <div className="form-actions">
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? t("Creating…") : t("Create repository")}
        </button>
        <button type="button" className="btn" onClick={onCancel}>{t("Cancel")} </button>
      </div>
    </form>
  )
}

export function ExplorePage() {
  const [repos, setRepos] = useState<Repository[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [query, setQuery] = useState('')
  const [activeQuery, setActiveQuery] = useState('')

  const load = useCallback(async (search: string) => {
    setLoading(true)
    setError(null)
    try {
      const params = new URLSearchParams()
      if (search.trim()) params.set('q', search.trim())
      const suffix = params.toString() ? `?${params.toString()}` : ''
      const data = await api.get<{ repositories: Repository[] }>(`/api/v1/explore/repositories${suffix}`)
      setRepos(data.repositories || [])
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load('')
  }, [load])

  function submitSearch(event: FormEvent) {
    event.preventDefault()
    setActiveQuery(query.trim())
    void load(query)
  }

  function clearSearch() {
    setQuery('')
    setActiveQuery('')
    void load('')
  }

  return (
    <div>
      <PageHeader
        title={t("Explore")}
        subtitle={
          activeQuery
            ? t('{n} matching “{q}”', { n: repos.length, q: activeQuery })
            : t("Public repositories hosted on this instance.")
        }
      />
      <form className="card inline-form search-bar" onSubmit={submitSearch}>
        <input
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder={t("Search public repositories by name, description, or owner…")}
          aria-label={t("Search public repositories")}
        />
        <button type="submit" className="btn btn-primary">{t("Search")} </button>
        {activeQuery ? (
          <button type="button" className="btn" onClick={clearSearch}>{t("Clear")} </button>
        ) : null}
      </form>
      <ErrorBanner message={error} />
      {loading ? (
        <LoadingBlock />
      ) : repos.length === 0 ? (
        <EmptyState title={activeQuery ? t("No matching repositories") : t("Nothing public yet")}>
          <p className="muted">
            {activeQuery ? t("Try a different search term.") : t("Public repositories will appear here.")}
          </p>
        </EmptyState>
      ) : (
        <div className="repo-grid">
          {repos.map((repo) => (
            <RepoCard key={repo.id} repo={repo} />
          ))}
        </div>
      )}
    </div>
  )
}

export function LoginPage() {
  const { actor, login, loginWithPasskey } = useAuth()
  const navigate = useNavigate()
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  if (actor) {
    return <Navigate to="/" replace />
  }

  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await login(username, password, code)
      navigate('/')
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function submitPasskey() {
    if (!username.trim()) {
      setError(t("Enter your username first."))
      return
    }
    setBusy(true)
    setError(null)
    try {
      await loginWithPasskey(username.trim())
      navigate('/')
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-page">
      <form className="card form-card auth-card" onSubmit={submit}>
        <p className="eyebrow">{t("Welcome back")}</p>
        <h1>{t("Sign in to")} {window.location.host}</h1>
        <ErrorBanner message={error} />
        <label>
          <span>{t("Username")}</span>
          <input value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="username" required />
        </label>
        <label>
          <span>{t("Password")}</span>
          <input
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            autoComplete="current-password"
            required
          />
        </label>
        <label>
          <span>{t("Two-factor code (if enabled)")}</span>
          <input value={code} onChange={(e) => setCode(e.target.value)} autoComplete="one-time-code" placeholder={t("123456 or recovery code")} />
        </label>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? t("Signing in…") : t("Sign in")}
        </button>
        {passkeysSupported() ? (
          <button type="button" className="btn" disabled={busy || !username.trim()} onClick={() => void submitPasskey()}>{t("Sign in with a passkey")} </button>
        ) : null}
        <p className="muted">
          <Link to="/forgot-password">{t("Forgot password?")}</Link>
        </p>
        <p className="muted">{t("New here?")} <Link to="/register">{t("Create an account")}</Link>
        </p>
      </form>
    </div>
  )
}

export function ForgotPasswordPage() {
  const [email, setEmail] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const [resetToken, setResetToken] = useState<string | null>(null)

  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setMessage(null)
    setResetToken(null)
    try {
      const data = await api.post<{ message: string; resetToken?: string }>('/api/v1/auth/password-reset/request', {
        email,
      })
      setMessage(data.message)
      if (data.resetToken) setResetToken(data.resetToken)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-page">
      <form className="card form-card auth-card" onSubmit={submit}>
        <p className="eyebrow">{t("Account recovery")}</p>
        <h1>{t("Reset your password")}</h1>
        <p className="muted">{t("Enter the email address configured on your account.")}</p>
        <ErrorBanner message={error} />
        <SuccessBanner message={message || undefined} />
        {resetToken ? (
          <p className="muted small">{t("Development reset link:")} <Link to={`/reset-password?token=${encodeURIComponent(resetToken)}`}>{t("Continue to reset password")}</Link>
          </p>
        ) : null}
        <label>
          <span>{t("Email")}</span>
          <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} autoComplete="email" required />
        </label>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? t("Sending…") : t("Send reset link")}
        </button>
        <p className="muted">
          <Link to="/login">{t("Back to sign in")}</Link>
        </p>
      </form>
    </div>
  )
}

export function ResetPasswordPage() {
  const [params] = useSearchParams()
  const navigate = useNavigate()
  const token = params.get('token') || ''
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function submit(event: FormEvent) {
    event.preventDefault()
    if (password !== confirm) {
      setError(t("Passwords do not match."))
      return
    }
    setBusy(true)
    setError(null)
    try {
      await api.post('/api/v1/auth/password-reset/confirm', { token, newPassword: password })
      navigate('/login', { replace: true })
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-page">
      <form className="card form-card auth-card" onSubmit={submit}>
        <p className="eyebrow">{t("Account recovery")}</p>
        <h1>{t("Choose a new password")}</h1>
        <ErrorBanner message={error} />
        {!token ? <p className="muted">{t("This reset link is missing a token.")}</p> : null}
        <label>
          <span>{t("New password")}</span>
          <input
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            minLength={10}
            autoComplete="new-password"
            required
          />
        </label>
        <label>
          <span>{t("Confirm password")}</span>
          <input
            type="password"
            value={confirm}
            onChange={(e) => setConfirm(e.target.value)}
            minLength={10}
            autoComplete="new-password"
            required
          />
        </label>
        <button type="submit" className="btn btn-primary" disabled={busy || !token}>
          {busy ? t("Saving…") : t("Reset password")}
        </button>
        <p className="muted">
          <Link to="/login">{t("Back to sign in")}</Link>
        </p>
      </form>
    </div>
  )
}

export function RegisterPage() {
  const { actor, register, instance } = useAuth()
  const navigate = useNavigate()
  const [username, setUsername] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  if (actor) {
    return <Navigate to="/" replace />
  }

  async function submit(event: FormEvent) {
    event.preventDefault()
    if (password !== confirm) {
      setError(t("Passwords do not match."))
      return
    }
    setBusy(true)
    setError(null)
    try {
      await register(username, password, email)
      navigate('/')
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-page">
      <form className="card form-card auth-card" onSubmit={submit}>
        <p className="eyebrow">{t("Join")} {instance?.name || window.location.host}</p>
        <h1>{t("Create your account")}</h1>
        <p className="muted">{t("Your identity will be")} <code>username@{instance?.domain || window.location.host}</code>.
        </p>
        <ErrorBanner message={error} />
        <label>
          <span>{t("Username")}</span>
          <input
            value={username}
            onChange={(e) => setUsername(e.target.value)}
            placeholder="alice"
            pattern="[a-z0-9][a-z0-9-]{1,38}"
            autoComplete="username"
            required
          />
        </label>
        <label>
          <span>{t("Email (optional, for password recovery)")}</span>
          <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} autoComplete="email" />
        </label>
        <label>
          <span>{t("Password")}</span>
          <input
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            minLength={10}
            autoComplete="new-password"
            required
          />
        </label>
        <label>
          <span>{t("Confirm password")}</span>
          <input
            type="password"
            value={confirm}
            onChange={(e) => setConfirm(e.target.value)}
            minLength={10}
            autoComplete="new-password"
            required
          />
        </label>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? t("Creating account…") : t("Create account")}
        </button>
        <p className="muted">{t("Already registered?")} <Link to="/login">{t("Sign in")}</Link>
        </p>
      </form>
    </div>
  )
}

export function UserProfilePage() {
  const { username } = useParams()
  const [data, setData] = useState<{ actor: Actor; repositories: Repository[] } | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    setLoading(true)
    setError(null)
    api
      .get<{ actor: Actor; repositories: Repository[] }>(`/api/v1/users/${encodeURIComponent(username || '')}`)
      .then(setData)
      .catch((err) => setError(errorMessage(err)))
      .finally(() => setLoading(false))
  }, [username])

  if (loading) return <LoadingBlock />
  if (error) return <ErrorBanner message={error} />
  if (!data) return <EmptyState title={t("User not found")} />

  const { actor, repositories } = data
  return (
    <div>
      <section className="card profile-card">
        <Avatar name={actor.displayName || actor.username} src={actor.avatarUrl} size="lg" />
        <div>
          <h1>{actor.displayName || actor.username}</h1>
          <p className="actor-handle">
            {actor.display} <span className="instance-pill">{actor.domain}</span>
          </p>
          {actor.bio ? <TextBlock text={actor.bio} /> : <p className="muted">{t("No bio yet.")}</p>}
          <p className="muted small">{t("Joined")} {formatDate(actor.createdAt)}</p>
        </div>
      </section>
      <PageHeader title={t("Public repositories")} subtitle={t('{n} public repositories', { n: repositories.length })} />
      {repositories.length === 0 ? (
        <EmptyState title={t("No public repositories")} />
      ) : (
        <div className="repo-grid">
          {repositories.map((repo) => (
            <RepoCard key={repo.id} repo={repo} />
          ))}
        </div>
      )}
    </div>
  )
}

export function SettingsPage() {
  const { actor, loading, updateActor } = useAuth()
  const [displayName, setDisplayName] = useState('')
  const [bio, setBio] = useState('')
  const [avatarUrl, setAvatarUrl] = useState('')
  const [profileMessage, setProfileMessage] = useState<string | null>(null)
  const [profileError, setProfileError] = useState<string | null>(null)
  const [savingProfile, setSavingProfile] = useState(false)

  const [tokens, setTokens] = useState<APIToken[]>([])
  const [tokenName, setTokenName] = useState('')
  const [tokenScopeApi, setTokenScopeApi] = useState(true)
  const [tokenScopeGit, setTokenScopeGit] = useState(true)
  const [tokenExpiryDays, setTokenExpiryDays] = useState('')
  const [newToken, setNewToken] = useState<string | null>(null)
  const [tokenError, setTokenError] = useState<string | null>(null)
  const [tokenBusy, setTokenBusy] = useState(false)
  const [sshKeys, setSshKeys] = useState<
    Array<{ id: string; name: string; keyType: string; fingerprint: string; createdAt: string; lastUsedAt?: string }>
  >([])
  const [sshKeyName, setSshKeyName] = useState('')
  const [sshPublicKey, setSshPublicKey] = useState('')
  const [sshError, setSshError] = useState<string | null>(null)
  const [sshMessage, setSshMessage] = useState<string | null>(null)
  const [sshBusy, setSshBusy] = useState(false)
  const [passkeys, setPasskeys] = useState<
    Array<{ id: string; name: string; signCount: number; createdAt: string; lastUsedAt?: string }>
  >([])
  const [passkeyName, setPasskeyName] = useState('')
  const [passkeyError, setPasskeyError] = useState<string | null>(null)
  const [passkeyMessage, setPasskeyMessage] = useState<string | null>(null)
  const [passkeyBusy, setPasskeyBusy] = useState(false)

  const [accountEmail, setAccountEmail] = useState('')
  const [savedEmail, setSavedEmail] = useState('')
  const [emailError, setEmailError] = useState<string | null>(null)
  const [emailMessage, setEmailMessage] = useState<string | null>(null)
  const [emailBusy, setEmailBusy] = useState(false)
  const [emailVerified, setEmailVerified] = useState(false)
  const [verifyMessage, setVerifyMessage] = useState<string | null>(null)
  const [verifyError, setVerifyError] = useState<string | null>(null)
  const [verifyBusy, setVerifyBusy] = useState(false)
  const [totpEnabled, setTotpEnabled] = useState(false)
  const [totpSetup, setTotpSetup] = useState<{ secret: string; otpauthUri: string } | null>(null)
  const [totpCode, setTotpCode] = useState('')
  const [recoveryCodes, setRecoveryCodes] = useState<string[]>([])
  const [totpError, setTotpError] = useState<string | null>(null)
  const [totpMessage, setTotpMessage] = useState<string | null>(null)
  const [totpBusy, setTotpBusy] = useState(false)
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [passwordError, setPasswordError] = useState<string | null>(null)
  const [passwordMessage, setPasswordMessage] = useState<string | null>(null)
  const [passwordBusy, setPasswordBusy] = useState(false)
  const [sessions, setSessions] = useState<SessionInfo[]>([])
  const [sessionError, setSessionError] = useState<string | null>(null)
  const [sessionMessage, setSessionMessage] = useState<string | null>(null)
  const [sessionBusy, setSessionBusy] = useState(false)
  const [keyMessage, setKeyMessage] = useState<string | null>(null)
  const [keyError, setKeyError] = useState<string | null>(null)
  const [keyBusy, setKeyBusy] = useState(false)
  const [notifPrefs, setNotifPrefs] = useState<Record<string, boolean>>({})
  const [notifMessage, setNotifMessage] = useState<string | null>(null)
  const [notifError, setNotifError] = useState<string | null>(null)
  const [deletePassword, setDeletePassword] = useState('')
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const [deleteBusy, setDeleteBusy] = useState(false)

  useEffect(() => {
    if (actor) {
      api
        .get<{ preferences: Record<string, boolean> }>('/api/v1/notifications/preferences')
        .then((data) => setNotifPrefs(data.preferences || {}))
        .catch(() => undefined)
      setDisplayName(actor.displayName || actor.username)
      setBio(actor.bio || '')
      setAvatarUrl(actor.avatarUrl || '')
      api
        .get<{ email?: string; emailVerified?: boolean }>('/api/v1/auth/me')
        .then((me) => {
          setAccountEmail(me.email || '')
          setSavedEmail(me.email || '')
          setEmailVerified(Boolean(me.emailVerified))
        })
        .catch(() => undefined)
    }
  }, [actor])

  async function rotateActorKey() {
    if (!window.confirm(t("Rotate your actor signing key? Previous keys are revoked for new activities."))) return
    setKeyBusy(true)
    setKeyError(null)
    setKeyMessage(null)
    try {
      const data = await api.post<{ keyId: string }>('/api/v1/user/keys/rotate')
      setKeyMessage(t('Actor key rotated. Active key: {keyId}', { keyId: data.keyId }))
    } catch (err) {
      setKeyError(errorMessage(err))
    } finally {
      setKeyBusy(false)
    }
  }

  async function toggleNotificationPref(category: string, enabled: boolean) {
    setNotifError(null)
    setNotifMessage(null)
    const next = { ...notifPrefs, [category]: enabled }
    setNotifPrefs(next)
    try {
      const data = await api.put<{ preferences: Record<string, boolean> }>('/api/v1/notifications/preferences', {
        preferences: { [category]: enabled },
      })
      setNotifPrefs(data.preferences || next)
      setNotifMessage(t("Notification preferences saved."))
    } catch (err) {
      setNotifError(errorMessage(err))
    }
  }

  async function deleteAccount(event: FormEvent) {
    event.preventDefault()
    if (!window.confirm(t("Delete your account? This cannot be undone."))) return
    setDeleteBusy(true)
    setDeleteError(null)
    try {
      await api.delete('/api/v1/user')
      window.location.href = '/'
    } catch (err) {
      setDeleteError(errorMessage(err))
    } finally {
      setDeleteBusy(false)
    }
  }

  async function requestEmailVerification() {
    setVerifyBusy(true)
    setVerifyError(null)
    setVerifyMessage(null)
    try {
      const data = await api.post<{ message: string; sent: boolean; verificationToken?: string }>(
        '/api/v1/user/email/verification/request',
      )
      setVerifyMessage(
        data.verificationToken
          ? t('Verification link: {url}', { url: `/verify-email?token=${encodeURIComponent(data.verificationToken)}` })
          : t('Verification email sent.'),
      )
    } catch (err) {
      setVerifyError(errorMessage(err))
    } finally {
      setVerifyBusy(false)
    }
  }

  async function startTOTPSetup() {
    setTotpBusy(true)
    setTotpError(null)
    setTotpMessage(null)
    try {
      const data = await api.post<{ secret: string; otpauthUri: string }>('/api/v1/user/totp/setup')
      setTotpSetup(data)
      setRecoveryCodes([])
    } catch (err) {
      setTotpError(errorMessage(err))
    } finally {
      setTotpBusy(false)
    }
  }

  async function enableTOTP(event: FormEvent) {
    event.preventDefault()
    setTotpBusy(true)
    setTotpError(null)
    setTotpMessage(null)
    try {
      const data = await api.post<{ recoveryCodes: string[] }>('/api/v1/user/totp/enable', { code: totpCode })
      setRecoveryCodes(data.recoveryCodes || [])
      setTotpEnabled(true)
      setTotpSetup(null)
      setTotpCode('')
      setTotpMessage('Two-factor authentication enabled.')
    } catch (err) {
      setTotpError(errorMessage(err))
    } finally {
      setTotpBusy(false)
    }
  }

  async function disableTOTP(event: FormEvent) {
    event.preventDefault()
    setTotpBusy(true)
    setTotpError(null)
    setTotpMessage(null)
    try {
      await api.post('/api/v1/user/totp/disable', { code: totpCode })
      setTotpEnabled(false)
      setTotpCode('')
      setRecoveryCodes([])
      setTotpMessage('Two-factor authentication disabled.')
    } catch (err) {
      setTotpError(errorMessage(err))
    } finally {
      setTotpBusy(false)
    }
  }

  async function saveEmail(event: FormEvent) {
    event.preventDefault()
    setEmailBusy(true)
    setEmailError(null)
    setEmailMessage(null)
    try {
      const data = await api.put<{ email: string }>('/api/v1/user/email', { email: accountEmail })
      setAccountEmail(data.email)
      setSavedEmail(data.email)
      setEmailVerified(false)
      setEmailMessage(data.email ? t('Email updated. Re-verify to confirm it.') : t('Email cleared.'))
    } catch (err) {
      setEmailError(errorMessage(err))
    } finally {
      setEmailBusy(false)
    }
  }

  async function changePassword(event: FormEvent) {
    event.preventDefault()
    if (newPassword !== confirmPassword) {
      setPasswordError('New passwords do not match.')
      return
    }
    setPasswordBusy(true)
    setPasswordError(null)
    setPasswordMessage(null)
    try {
      await api.patch('/api/v1/user/password', { currentPassword, newPassword })
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      setPasswordMessage(t("Password changed. Other sessions were signed out."))
    } catch (err) {
      setPasswordError(errorMessage(err))
    } finally {
      setPasswordBusy(false)
    }
  }

  const loadTokens = useCallback(async () => {
    try {
      const data = await api.get<{ tokens: APIToken[] }>('/api/v1/tokens')
      setTokens(data.tokens || [])
      setTokenError(null)
    } catch (err) {
      setTokenError(errorMessage(err))
    }
  }, [])

  const loadSSHKeys = useCallback(async () => {
    try {
      const data = await api.get<{ keys: Array<{ id: string; name: string; keyType: string; fingerprint: string; createdAt: string; lastUsedAt?: string }> }>(
        '/api/v1/user/ssh-keys',
      )
      setSshKeys(data.keys || [])
      setSshError(null)
    } catch (err) {
      setSshError(errorMessage(err))
    }
  }, [])

  const loadSessions = useCallback(async () => {
    try {
      const data = await api.get<{ sessions: SessionInfo[] }>('/api/v1/user/sessions')
      setSessions(data.sessions || [])
      setSessionError(null)
    } catch (err) {
      setSessionError(errorMessage(err))
    }
  }, [])

  const loadPasskeys = useCallback(async () => {
    try {
      const data = await api.get<{
        passkeys: Array<{ id: string; name: string; signCount: number; createdAt: string; lastUsedAt?: string }>
      }>('/api/v1/user/passkeys')
      setPasskeys(data.passkeys || [])
      setPasskeyError(null)
    } catch (err) {
      setPasskeyError(errorMessage(err))
    }
  }, [])

  useEffect(() => {
    if (actor) {
      void loadTokens()
      void loadSSHKeys()
      void loadPasskeys()
      void loadSessions()
      api
        .get<{ enabled: boolean }>('/api/v1/user/totp')
        .then((data) => setTotpEnabled(Boolean(data.enabled)))
        .catch(() => undefined)
    }
  }, [actor, loadTokens, loadSSHKeys, loadPasskeys, loadSessions])

  if (loading) return <LoadingBlock />
  if (!actor) {
    return (
      <EmptyState title={t("Sign in required")}>
        <Link to="/login" className="btn btn-primary">{t("Sign in")} </Link>
      </EmptyState>
    )
  }

  async function saveProfile(event: FormEvent) {
    event.preventDefault()
    setSavingProfile(true)
    setProfileError(null)
    setProfileMessage(null)
    try {
      const data = await api.patch<{ actor: Actor }>('/api/v1/user', { displayName, bio, avatarUrl })
      updateActor(data.actor)
      setProfileMessage(t("Profile updated."))
    } catch (err) {
      setProfileError(errorMessage(err))
    } finally {
      setSavingProfile(false)
    }
  }

  async function createToken(event: FormEvent) {
    event.preventDefault()
    setTokenBusy(true)
    setTokenError(null)
    setNewToken(null)
    try {
      const scopes: string[] = []
      if (tokenScopeApi) scopes.push('api')
      if (tokenScopeGit) scopes.push('git')
      const data = await api.post<{ token: string; metadata: APIToken }>('/api/v1/tokens', {
        name: tokenName,
        scopes,
        expiresInDays: Number.parseInt(tokenExpiryDays, 10) || 0,
      })
      setNewToken(data.token)
      setTokenName('')
      setTokenExpiryDays('')
      await loadTokens()
    } catch (err) {
      setTokenError(errorMessage(err))
    } finally {
      setTokenBusy(false)
    }
  }

  async function addSSHKey(event: FormEvent) {
    event.preventDefault()
    setSshBusy(true)
    setSshError(null)
    setSshMessage(null)
    try {
      await api.post('/api/v1/user/ssh-keys', { name: sshKeyName, publicKey: sshPublicKey })
      setSshKeyName('')
      setSshPublicKey('')
      setSshMessage(t("SSH key added."))
      await loadSSHKeys()
    } catch (err) {
      setSshError(errorMessage(err))
    } finally {
      setSshBusy(false)
    }
  }

  async function deleteSSHKey(id: string) {
    setSshError(null)
    setSshMessage(null)
    try {
      await api.delete(`/api/v1/user/ssh-keys/${id}`)
      await loadSSHKeys()
    } catch (err) {
      setSshError(errorMessage(err))
    }
  }

  async function revokeSession(id: string) {
    setSessionBusy(true)
    setSessionError(null)
    setSessionMessage(null)
    try {
      await api.delete(`/api/v1/user/sessions/${encodeURIComponent(id)}`)
      setSessionMessage(t("Session revoked."))
      await loadSessions()
    } catch (err) {
      setSessionError(errorMessage(err))
    } finally {
      setSessionBusy(false)
    }
  }

  async function revokeOtherSessions() {
    setSessionBusy(true)
    setSessionError(null)
    setSessionMessage(null)
    try {
      const data = await api.post<{ revoked: number }>('/api/v1/user/sessions/revoke-others')
      setSessionMessage(t('Signed out {n} other sessions.', { n: data.revoked }))
      await loadSessions()
    } catch (err) {
      setSessionError(errorMessage(err))
    } finally {
      setSessionBusy(false)
    }
  }

  async function addPasskey() {
    setPasskeyBusy(true)
    setPasskeyError(null)
    setPasskeyMessage(null)
    try {
      const options = await api.post<Record<string, unknown>>('/api/v1/user/passkeys/options', {})
      const payload = await createPasskeyCredential(options, passkeyName.trim() || 'Passkey')
      await api.post('/api/v1/user/passkeys', payload)
      setPasskeyName('')
      setPasskeyMessage(t("Passkey added."))
      await loadPasskeys()
    } catch (err) {
      setPasskeyError(errorMessage(err))
    } finally {
      setPasskeyBusy(false)
    }
  }

  async function deletePasskey(id: string) {
    setPasskeyError(null)
    setPasskeyMessage(null)
    try {
      await api.delete(`/api/v1/user/passkeys/${id}`)
      await loadPasskeys()
    } catch (err) {
      setPasskeyError(errorMessage(err))
    }
  }

  async function revokeToken(id: string) {
    setTokenError(null)
    try {
      await api.delete(`/api/v1/tokens/${id}`)
      await loadTokens()
    } catch (err) {
      setTokenError(errorMessage(err))
    }
  }

  return (
    <div className="settings-layout">
      <PageHeader title={t("Settings")} subtitle={t("Manage your profile and access tokens.")} />

      <section className="card form-card">
        <h2>{t("Profile")}</h2>
        <ErrorBanner message={profileError} />
        <SuccessBanner message={profileMessage} />
        <form onSubmit={saveProfile} className="form-stack">
          <div className="form-grid">
            <label>
              <span>{t("Display name")}</span>
              <input value={displayName} onChange={(e) => setDisplayName(e.target.value)} maxLength={100} />
            </label>
            <label>
              <span>{t("Avatar URL")}</span>
              <input
                value={avatarUrl}
                onChange={(e) => setAvatarUrl(e.target.value)}
                placeholder="https://…"
                maxLength={500}
              />
            </label>
          </div>
          <label>
            <span>{t("Bio")}</span>
            <textarea value={bio} onChange={(e) => setBio(e.target.value)} rows={3} maxLength={1000} />
          </label>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={savingProfile}>
              {savingProfile ? t("Saving…") : t("Save profile")}
            </button>
            <span className="muted small">{t("Identity:")} <ActorLink uri={actor.uri} /> · {actor.isAdmin ? t("instance admin") : t("member")}
            </span>
          </div>
        </form>
      </section>

      <section className="card form-card">
        <h2>{t("Account security")}</h2>
        <p className="muted">{t("Your email is private and only used for password recovery.")}</p>
        <ErrorBanner message={emailError} />
        <SuccessBanner message={emailMessage} />
        <form onSubmit={saveEmail} className="inline-form">
          <input
            type="email"
            value={accountEmail}
            onChange={(e) => setAccountEmail(e.target.value)}
            placeholder="you@example.com"
            aria-label={t("Account email")}
          />
          <button type="submit" className="btn" disabled={emailBusy || accountEmail === savedEmail}>
            {emailBusy ? t("Saving…") : t("Save email")}
          </button>
        </form>
        {savedEmail ? (
          <p className="muted small">{t("Verification:")} {emailVerified ? t('verified') : t('not verified')}{' '}
            {!emailVerified ? (
              <button type="button" className="btn btn-small" disabled={verifyBusy} onClick={() => void requestEmailVerification()}>
                {verifyBusy ? t("Sending…") : t("Send verification email")}
              </button>
            ) : null}
          </p>
        ) : null}
        <ErrorBanner message={verifyError} />
        <SuccessBanner message={verifyMessage} />
        <hr className="divider" />
        <h3>{t("Change password")}</h3>
        <ErrorBanner message={passwordError} />
        <SuccessBanner message={passwordMessage} />
        <form onSubmit={changePassword} className="form-stack">
          <div className="form-grid">
            <label>
              <span>{t("Current password")}</span>
              <input
                type="password"
                value={currentPassword}
                onChange={(e) => setCurrentPassword(e.target.value)}
                autoComplete="current-password"
                required
              />
            </label>
            <label>
              <span>{t("New password")}</span>
              <input
                type="password"
                value={newPassword}
                onChange={(e) => setNewPassword(e.target.value)}
                minLength={10}
                autoComplete="new-password"
                required
              />
            </label>
            <label>
              <span>{t("Confirm new password")}</span>
              <input
                type="password"
                value={confirmPassword}
                onChange={(e) => setConfirmPassword(e.target.value)}
                minLength={10}
                autoComplete="new-password"
                required
              />
            </label>
          </div>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={passwordBusy}>
              {passwordBusy ? t("Saving…") : t("Change password")}
            </button>
          </div>
        </form>
      </section>

      <section className="card form-card">
        <h2>{t("Signing key")}</h2>
        <p className="muted">{t("Your actor key signs federation activities. Rotate it if you suspect it was compromised.")}</p>
        <ErrorBanner message={keyError} />
        <SuccessBanner message={keyMessage} />
        <button type="button" className="btn" onClick={() => void rotateActorKey()} disabled={keyBusy}>
          {keyBusy ? t("Rotating…") : t("Rotate actor key")}
        </button>
      </section>

      <section className="card form-card">
        <h2>{t("Notification preferences")}</h2>
        <p className="muted">{t("Choose which notifications you want to receive.")}</p>
        <ErrorBanner message={notifError} />
        <SuccessBanner message={notifMessage} />
        {['issues', 'pull_requests', 'reviews', 'mentions', 'email'].map((category) => (
          <label key={category} className="checkbox-row">
            <input
              type="checkbox"
              checked={notifPrefs[category] !== false}
              onChange={(e) => void toggleNotificationPref(category, e.target.checked)}
            />
            <span>{category}</span>
          </label>
        ))}
      </section>

      <section className="card form-card">
        <h2>{t("Personal access tokens")}</h2>
        <p className="muted">{t("Use a token as the password for Git over HTTPS or the REST API. Tokens are shown once.")} </p>
        <ErrorBanner message={tokenError} />
        {newToken ? (
          <div className="banner banner-success token-reveal">
            <div>
              <strong>{t("New token")}</strong>
              <code>{newToken}</code>
            </div>
            <CopyButton value={newToken} />
          </div>
        ) : null}
        <form className="inline-form" onSubmit={createToken}>
          <input
            value={tokenName}
            onChange={(e) => setTokenName(e.target.value)}
            placeholder={t("Token name (e.g. laptop)")}
            maxLength={100}
            required
          />
          <label className="inline-check">
            <input type="checkbox" checked={tokenScopeApi} onChange={(e) => setTokenScopeApi(e.target.checked)} />
            <span>api</span>
          </label>
          <label className="inline-check">
            <input type="checkbox" checked={tokenScopeGit} onChange={(e) => setTokenScopeGit(e.target.checked)} />
            <span>git</span>
          </label>
          <input
            type="number"
            min={0}
            max={3650}
            value={tokenExpiryDays}
            onChange={(e) => setTokenExpiryDays(e.target.value)}
            placeholder={t("Expiry days (0 = never)")}
            aria-label={t("Expiry days")}
            style={{ width: '160px' }}
          />
          <button type="submit" className="btn btn-primary" disabled={tokenBusy || (!tokenScopeApi && !tokenScopeGit)}>
            {tokenBusy ? t("Creating…") : t("Create token")}
          </button>
        </form>
        {tokens.length === 0 ? (
          <p className="muted">{t("No tokens yet.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th>{t("Name")}</th>
                  <th>{t("Prefix")}</th>
                  <th>{t("Scopes")}</th>
                  <th>{t("Created")}</th>
                  <th>{t("Expires")}</th>
                  <th>{t("Last used")}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {tokens.map((token) => (
                  <tr key={token.id}>
                    <td>{token.name}</td>
                    <td>
                      <code>{token.prefix}…</code>
                    </td>
                    <td>{(token.scopes || []).join(', ') || 'api, git'}</td>
                    <td>{formatDate(token.createdAt)}</td>
                    <td>{token.expiresAt ? formatDate(token.expiresAt) : 'never'}</td>
                    <td>{token.lastUsedAt ? timeAgo(token.lastUsedAt) : 'never'}</td>
                    <td>
                      {token.revokedAt ? (
                        <span className="muted">{t("revoked")}</span>
                      ) : (
                        <button type="button" className="btn btn-small btn-danger" onClick={() => revokeToken(token.id)}>{t("Revoke")} </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card">
        <h2>{t("SSH keys")}</h2>
        <p className="muted">{t("Add an OpenSSH public key to clone and push over SSH using")} <code>ssh://git@host:port/owner/repo.git</code>.
        </p>
        <ErrorBanner message={sshError} />
        <SuccessBanner message={sshMessage} />
        <form className="form-stack" onSubmit={addSSHKey}>
          <div className="form-grid">
            <label>
              <span>{t("Key name")}</span>
              <input value={sshKeyName} onChange={(e) => setSshKeyName(e.target.value)} placeholder="laptop" maxLength={100} required />
            </label>
            <label>
              <span>{t("Public key")}</span>
              <textarea
                value={sshPublicKey}
                onChange={(e) => setSshPublicKey(e.target.value)}
                rows={2}
                placeholder="ssh-ed25519 AAAA…"
                required
              />
            </label>
          </div>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={sshBusy}>
              {sshBusy ? t("Adding…") : t("Add SSH key")}
            </button>
          </div>
        </form>
        {sshKeys.length === 0 ? (
          <p className="muted">{t("No SSH keys yet.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th>{t("Name")}</th>
                  <th>{t("Type")}</th>
                  <th>{t("Fingerprint")}</th>
                  <th>{t("Added")}</th>
                  <th>{t("Last used")}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {sshKeys.map((key) => (
                  <tr key={key.id}>
                    <td>{key.name}</td>
                    <td>{key.keyType}</td>
                    <td className="mono-wrap">{key.fingerprint}</td>
                    <td>{formatDate(key.createdAt)}</td>
                    <td>{key.lastUsedAt ? timeAgo(key.lastUsedAt) : 'never'}</td>
                    <td>
                      <button type="button" className="btn btn-small btn-danger" onClick={() => deleteSSHKey(key.id)}>{t("Remove")} </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card">
        <h2>{t("Active sessions")}</h2>
        <p className="muted">{t("Browser sessions signed in to your account. Revoking a session signs that browser out.")}</p>
        <ErrorBanner message={sessionError} />
        <SuccessBanner message={sessionMessage} />
        {sessions.length === 0 ? (
          <p className="muted">{t("No active browser sessions.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th>{t("Device")}</th>
                  <th>{t("IP")}</th>
                  <th>{t("Created")}</th>
                  <th>{t("Last seen")}</th>
                  <th>{t("Expires")}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {sessions.map((session) => (
                  <tr key={session.id}>
                    <td className="mono-wrap">
                      {session.userAgent || t('Unknown client')} {session.current ? <span className="badge">{t("current")}</span> : null}
                    </td>
                    <td>{session.ipAddress || '—'}</td>
                    <td>{formatDate(session.createdAt)}</td>
                    <td>{timeAgo(session.lastSeenAt)}</td>
                    <td>{formatDate(session.expiresAt)}</td>
                    <td>
                      {!session.current ? (
                        <button
                          type="button"
                          className="btn btn-small btn-danger"
                          disabled={sessionBusy}
                          onClick={() => void revokeSession(session.id)}
                        >{t("Revoke")} </button>
                      ) : null}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <div className="form-actions">
          <button type="button" className="btn" disabled={sessionBusy || sessions.length <= 1} onClick={() => void revokeOtherSessions()}>{t("Sign out other sessions")} </button>
        </div>
      </section>

      <section className="card form-card">
        <h2>{t("Two-factor authentication (TOTP)")}</h2>
        <p className="muted">{t("Use an authenticator app such as 1Password, Aegis, or Google Authenticator.")}</p>
        <ErrorBanner message={totpError} />
        <SuccessBanner message={totpMessage} />
        {totpEnabled ? (
          <form className="form-stack" onSubmit={disableTOTP}>
            <p className="muted">{t("TOTP is enabled. Enter a current code or recovery code to disable it.")}</p>
            <div className="inline-form">
              <input value={totpCode} onChange={(e) => setTotpCode(e.target.value)} placeholder="123456" required />
              <button type="submit" className="btn btn-danger" disabled={totpBusy}>{t("Disable TOTP")}</button>
            </div>
          </form>
        ) : totpSetup ? (
          <form className="form-stack" onSubmit={enableTOTP}>
            <p className="muted">{t("Add this secret to your authenticator app, then enter the 6-digit code to enable TOTP.")}</p>
            <div>
              <code>{totpSetup.secret}</code> <CopyButton value={totpSetup.secret} label={t("Copy secret")} />
            </div>
            <p className="small mono-wrap">{totpSetup.otpauthUri}</p>
            <div className="inline-form">
              <input value={totpCode} onChange={(e) => setTotpCode(e.target.value)} placeholder="123456" required />
              <button type="submit" className="btn btn-primary" disabled={totpBusy}>{t("Enable TOTP")}</button>
              <button type="button" className="btn" onClick={() => setTotpSetup(null)}>{t("Cancel")}</button>
            </div>
          </form>
        ) : (
          <button type="button" className="btn btn-primary" disabled={totpBusy} onClick={() => void startTOTPSetup()}>{t("Set up TOTP")} </button>
        )}
        {recoveryCodes.length > 0 ? (
          <div className="banner banner-success token-reveal">
            <div>
              <strong>{t("Recovery codes (shown once)")}</strong>
              <code>{recoveryCodes.join(' ')}</code>
            </div>
            <CopyButton value={recoveryCodes.join(' ')} label={t("Copy codes")} />
          </div>
        ) : null}
      </section>

      <section className="card form-card">
        <h2>{t("Passkeys")}</h2>
        <p className="muted">{t("Register a platform or security-key passkey to sign in without a password. Passkeys are bound to this instance domain and stored as public keys only.")} </p>
        <ErrorBanner message={passkeyError} />
        <SuccessBanner message={passkeyMessage} />
        {passkeysSupported() ? (
          <form
            className="inline-form"
            onSubmit={(event) => {
              event.preventDefault()
              void addPasskey()
            }}
          >
            <input
              value={passkeyName}
              onChange={(e) => setPasskeyName(e.target.value)}
              placeholder={t("Passkey name (e.g. laptop)")}
              maxLength={100}
              aria-label={t("Passkey name")}
            />
            <button type="submit" className="btn btn-primary" disabled={passkeyBusy}>
              {passkeyBusy ? t("Waiting for authenticator…") : t("Add passkey")}
            </button>
          </form>
        ) : (
          <p className="muted">{t("This browser does not expose WebAuthn passkeys.")}</p>
        )}
        {passkeys.length === 0 ? (
          <p className="muted">{t("No passkeys registered.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th>{t("Name")}</th>
                  <th>{t("Added")}</th>
                  <th>{t("Last used")}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {passkeys.map((passkey) => (
                  <tr key={passkey.id}>
                    <td>{passkey.name}</td>
                    <td>{formatDate(passkey.createdAt)}</td>
                    <td>{passkey.lastUsedAt ? timeAgo(passkey.lastUsedAt) : 'never'}</td>
                    <td>
                      <button type="button" className="btn btn-small btn-danger" onClick={() => void deletePasskey(passkey.id)}>{t("Remove")} </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card danger-zone">
        <h2>{t("Delete account")}</h2>
        <p className="muted">{t("Soft-deletes your account and revokes sessions and tokens. The last administrator cannot be deleted.")}</p>
        <ErrorBanner message={deleteError} />
        <form className="inline-form" onSubmit={deleteAccount}>
          <input
            type="password"
            value={deletePassword}
            onChange={(e) => setDeletePassword(e.target.value)}
            placeholder={t("Current password")}
            required
            aria-label={t("Current password")}
          />
          <button type="submit" className="btn btn-danger" disabled={deleteBusy}>
            {deleteBusy ? t("Deleting…") : t("Delete account")}
          </button>
        </form>
      </section>
    </div>
  )
}

export function NotificationsPage() {
  const { actor, loading } = useAuth()
  const navigate = useNavigate()
  const [items, setItems] = useState<Notification[]>([])
  const [unreadCount, setUnreadCount] = useState(0)
  const [filter, setFilter] = useState<'all' | 'unread'>('all')
  const [hasMoreNotifications, setHasMoreNotifications] = useState(false)
  const [loadingMoreNotifications, setLoadingMoreNotifications] = useState(false)
  const [loadingNotifications, setLoadingNotifications] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const load = useCallback(async () => {
    setLoadingNotifications(true)
    setError(null)
    try {
      const params = new URLSearchParams()
      if (filter === 'unread') params.set('unread', '1')
      params.set('limit', '30')
      const data = await api.get<{ notifications: Notification[]; unreadCount: number }>(
        `/api/v1/notifications?${params.toString()}`,
      )
      const list = data.notifications || []
      setItems(list)
      setHasMoreNotifications(list.length === 30)
      setUnreadCount(data.unreadCount || 0)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoadingNotifications(false)
    }
  }, [filter])

  useEffect(() => {
    if (actor) void load()
  }, [actor, load])

  async function loadMoreNotifications() {
    setLoadingMoreNotifications(true)
    try {
      const params = new URLSearchParams()
      if (filter === 'unread') params.set('unread', '1')
      params.set('limit', '30')
      params.set('offset', String(items.length))
      const data = await api.get<{ notifications: Notification[]; unreadCount: number }>(
        `/api/v1/notifications?${params.toString()}`,
      )
      const list = data.notifications || []
      setItems((current) => [...current, ...list])
      setHasMoreNotifications(list.length === 30)
      setUnreadCount(data.unreadCount || 0)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoadingMoreNotifications(false)
    }
  }

  if (loading) return <LoadingBlock />
  if (!actor) {
    return (
      <EmptyState title={t("Sign in required")}>
        <Link to="/login" className="btn btn-primary">{t("Sign in")} </Link>
      </EmptyState>
    )
  }

  function subjectPath(uri: string): string {
    if (!uri) return '/'
    try {
      const parsed = new URL(uri)
      return parsed.pathname + parsed.search + parsed.hash
    } catch {
      return uri.startsWith('/') ? uri : '/'
    }
  }

  function actionLabel(type: string): string {
    switch (type) {
      case 'issue.create':
        return t('opened an issue')
      case 'issue.comment':
        return t('commented on')
      case 'issue.update':
        return t('updated')
      case 'issue.close':
        return t('closed')
      case 'issue.reopen':
        return t('reopened')
      case 'pull_request.create':
        return t('opened a pull request')
      case 'pull_request.update':
        return 'updated'
      case 'pull_request.review':
        return t('reviewed')
      case 'pull_request.comment':
        return 'commented on'
      case 'pull_request.merge':
        return t('merged')
      case 'pull_request.close':
        return 'closed'
      case 'pull_request.ready':
        return t('marked ready')
      case 'mention':
        return t('mentioned you in')
      default:
        return type.replace(/_/g, ' ')
    }
  }

  async function openNotification(item: Notification) {
    try {
      if (!item.read) {
        await api.post(`/api/v1/notifications/${encodeURIComponent(item.id)}/read`)
      }
      navigate(subjectPath(item.subjectUri))
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function markRead(event: MouseEvent, item: Notification) {
    event.stopPropagation()
    try {
      await api.post(`/api/v1/notifications/${encodeURIComponent(item.id)}/read`)
      setItems((current) => current.map((n) => (n.id === item.id ? { ...n, read: true } : n)))
      setUnreadCount((count) => Math.max(0, count - (item.read ? 0 : 1)))
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function removeNotification(event: MouseEvent, item: Notification) {
    event.stopPropagation()
    try {
      await api.delete(`/api/v1/notifications/${encodeURIComponent(item.id)}`)
      setItems((current) => current.filter((n) => n.id !== item.id))
      if (!item.read) setUnreadCount((count) => Math.max(0, count - 1))
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function markAllRead() {
    setBusy(true)
    setError(null)
    try {
      await api.post('/api/v1/notifications/read-all')
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div>
      <PageHeader
        title={t("Notifications")}
        subtitle={t('{n} unread notifications', { n: unreadCount })}
        actions={
          <div className="button-row">
            <div className="segmented" role="group" aria-label={t("Notification filter")}>
              <button
                type="button"
                className={filter === 'all' ? 'btn btn-small btn-primary' : 'btn btn-small'}
                onClick={() => setFilter('all')}
              >{t("All")} </button>
              <button
                type="button"
                className={filter === 'unread' ? 'btn btn-small btn-primary' : 'btn btn-small'}
                onClick={() => setFilter('unread')}
              >{t("Unread")} </button>
            </div>
            <button type="button" className="btn btn-small" disabled={busy || unreadCount === 0} onClick={() => void markAllRead()}>
              {busy ? t("Working…") : t("Mark all read")}
            </button>
          </div>
        }
      />
      <ErrorBanner message={error} />
      {loadingNotifications ? (
        <LoadingBlock />
      ) : items.length === 0 ? (
        <EmptyState title={filter === 'unread' ? t("You are all caught up") : t("No notifications yet")}>
          <p className="muted">{t("Activity on your repositories and mentions will appear here.")}</p>
        </EmptyState>
      ) : (
        <div className="notification-list">
          {items.map((item) => (
            <article
              key={item.id}
              className={item.read ? 'card notification-item' : 'card notification-item unread'}
              role="button"
              tabIndex={0}
              onClick={() => void openNotification(item)}
              onKeyDown={(event) => {
                if (event.key === 'Enter' || event.key === ' ') {
                  event.preventDefault()
                  void openNotification(item)
                }
              }}
            >
              <div className="notification-main">
                <div className="notification-headline">
                  <ActorLink uri={item.actor} />
                  <span className="muted">{actionLabel(item.type)}</span>
                  <Link
                    to={subjectPath(item.subjectUri)}
                    className="notification-subject"
                    onClick={(event) => event.stopPropagation()}
                  >
                    {item.title}
                  </Link>
                  {!item.read ? <span className="unread-dot" aria-label={t("Unread")} /> : null}
                </div>
                {item.body ? <p className="notification-body">{item.body}</p> : null}
                <span className="muted small">{timeAgo(item.createdAt)}</span>
              </div>
              <div className="notification-actions">
                {!item.read ? (
                  <button type="button" className="btn btn-small" onClick={(event) => void markRead(event, item)}>{t("Mark read")} </button>
                ) : null}
                <button type="button" className="btn btn-small btn-danger" onClick={(event) => void removeNotification(event, item)}>{t("Delete")} </button>
              </div>
            </article>
          ))}
          {hasMoreNotifications ? (
            <div className="form-actions">
              <button type="button" className="btn" onClick={() => void loadMoreNotifications()} disabled={loadingMoreNotifications}>
                {loadingMoreNotifications ? t("Loading…") : t("Load more")}
              </button>
            </div>
          ) : null}
        </div>
      )}
    </div>
  )
}

export function SearchPage() {
  const [params, setParams] = useSearchParams()
  const q = (params.get('q') || '').trim()
  const typeParam = (params.get('type') || 'all').toLowerCase()
  const type: 'all' | 'repositories' | 'issues' | 'users' | 'code' =
    typeParam === 'repositories' || typeParam === 'issues' || typeParam === 'users' || typeParam === 'code' ? typeParam : 'all'
  const [input, setInput] = useState(q)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [results, setResults] = useState<{
    repositories?: Repository[]
    issues?: SearchIssueItem[]
    users?: SearchUserItem[]
  } | null>(null)
  const [codeResults, setCodeResults] = useState<GlobalCodeSearchResult[]>([])

  useEffect(() => {
    setInput(q)
  }, [q])

  useEffect(() => {
    if (!q) {
      setResults(null)
      setLoading(false)
      return
    }
    let active = true
    setLoading(true)
    setError(null)
    const request =
      type === 'code'
        ? api
            .get<{ results: GlobalCodeSearchResult[] }>(`/api/v1/search/code?q=${encodeURIComponent(q)}&limit=100`)
            .then((data) => ({ code: data.results || [] }))
        : api.get<{ repositories?: Repository[]; issues?: SearchIssueItem[]; users?: SearchUserItem[] }>(
            `/api/v1/search?q=${encodeURIComponent(q)}&type=${encodeURIComponent(type)}&limit=30`,
          )
    request
      .then((data: { code?: GlobalCodeSearchResult[]; repositories?: Repository[]; issues?: SearchIssueItem[]; users?: SearchUserItem[] }) => {
        if (data.code) setCodeResults(data.code)
        if (active) setResults(data)
      })
      .catch((err) => {
        if (active) setError(errorMessage(err))
      })
      .finally(() => {
        if (active) setLoading(false)
      })
    return () => {
      active = false
    }
  }, [q, type])

  function submitSearch(event: FormEvent) {
    event.preventDefault()
    const next: Record<string, string> = {}
    if (input.trim()) next.q = input.trim()
    if (type !== 'all') next.type = type
    setParams(next, { replace: true })
  }

  function changeType(next: 'all' | 'repositories' | 'issues' | 'users' | 'code') {
    const nextParams: Record<string, string> = {}
    if (q) nextParams.q = q
    if (next !== 'all') nextParams.type = next
    setParams(nextParams, { replace: true })
  }

  const repositoryResults = results?.repositories || []
  const issueResults = results?.issues || []
  const userResults = results?.users || []
  const hasResults = repositoryResults.length + issueResults.length + userResults.length + codeResults.length > 0

  return (
    <div>
      <PageHeader
        title={t("Search")}
        subtitle={t("Search public and accessible repositories, issues, pull requests, and local users.")}
      />
      <form className="card inline-form search-bar" onSubmit={submitSearch}>
        <input
          value={input}
          onChange={(e) => setInput(e.target.value)}
          placeholder={t("Search repositories, issues, pull requests, or users…")}
          aria-label={t("Search query")}
        />
        <button type="submit" className="btn btn-primary">{t("Search")} </button>
      </form>
      <div className="button-row search-tabs" role="group" aria-label={t("Search scope")}>
        {(['all', 'repositories', 'issues', 'users', 'code'] as const).map((item) => (
          <button
            key={item}
            type="button"
            className={type === item ? 'btn btn-small btn-primary' : 'btn btn-small'}
            onClick={() => changeType(item)}
          >
            {item === 'issues' ? t("Issues & PRs") : item === 'users' ? t("Users") : item === 'code' ? t("Code") : t(item[0].toUpperCase() + item.slice(1))}
          </button>
        ))}
      </div>
      <ErrorBanner message={error} />
      {!q ? (
        <EmptyState title={t("Start searching")}>
          <p className="muted">{t("Enter a keyword to search across Nexora.")}</p>
        </EmptyState>
      ) : loading ? (
        <LoadingBlock />
      ) : !hasResults ? (
        <EmptyState title={t("No results")}>
          <p className="muted">{t("Nothing matched “")}{q}{t("”.")}</p>
        </EmptyState>
      ) : (
        <div className="search-results">
          {codeResults.length > 0 ? (
            <section className="section">
              <h2>{t("Code ·")} {codeResults.length}</h2>
              <div className="card search-list">
                {codeResults.map((item) => (
                  <Link
                    key={`${item.repositoryId}-${item.path}-${item.line}`}
                    to={`/${item.repositoryOwner}/${item.repositoryName}/blob/${encodeURIComponent(item.defaultBranch)}?path=${encodeURIComponent(item.path)}`}
                    className="search-result-row"
                  >
                    <div>
                      <code>
                        {item.repositoryOwner}/{item.repositoryName}:{item.path}:{item.line}
                      </code>
                    </div>
                    <pre className="code-search-line">{item.text}</pre>
                  </Link>
                ))}
              </div>
            </section>
          ) : null}
          {repositoryResults.length > 0 ? (
            <section className="section">
              <h2>{t("Repositories ·")} {repositoryResults.length}</h2>
              <div className="repo-grid">
                {repositoryResults.map((repo) => (
                  <RepoCard key={repo.id} repo={repo} />
                ))}
              </div>
            </section>
          ) : null}
          {issueResults.length > 0 ? (
            <section className="section">
              <h2>{t("Issues & pull requests ·")} {issueResults.length}</h2>
              <div className="card search-list">
                {issueResults.map((item) => (
                  <Link
                    key={`${item.kind}-${item.id}`}
                    to={`/${item.repositoryOwner}/${item.repositoryName}/${item.kind === 'pull_request' ? 'pulls' : 'issues'}/${item.number}`}
                    className="search-result-row"
                  >
                    <div>
                      <span className="badge">{item.kind === 'pull_request' ? 'PR' : t("Issue")}</span>{' '}
                      <span className={`badge badge-state-${item.state}`}>{t(item.state)}</span>
                      <strong>{item.title}</strong>
                      <span className="muted"> #{item.number}</span>
                    </div>
                    <div className="muted small">
                      {item.repositoryOwner}/{item.repositoryName} · <ActorLink uri={item.author} /> · {timeAgo(item.updatedAt)}
                    </div>
                    {item.excerpt ? <p className="muted search-excerpt">{item.excerpt}</p> : null}
                  </Link>
                ))}
              </div>
            </section>
          ) : null}
          {userResults.length > 0 ? (
            <section className="section">
              <h2>{t("Users ·")} {userResults.length}</h2>
              <div className="card search-list">
                {userResults.map((user) => (
                  <Link key={user.id} to={`/users/${user.username}`} className="search-result-row user-result">
                    <Avatar name={user.displayName || user.username} src={user.avatarUrl} />
                    <div>
                      <strong>{user.displayName || user.username}</strong>{' '}
                      <span className="muted">@{user.username}@{user.domain}</span>
                      {user.bio ? <p className="muted search-excerpt">{user.bio}</p> : null}
                    </div>
                  </Link>
                ))}
              </div>
            </section>
          ) : null}
        </div>
      )}
    </div>
  )
}

export function VerifyEmailPage() {
  const [params] = useSearchParams()
  const token = params.get('token') || ''
  const [state, setState] = useState<'pending' | 'done' | 'error'>('pending')
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    if (!token) {
      setState('error')
      setError(t("Verification token is missing."))
      return
    }
    api
      .post('/api/v1/auth/email/verify', { token })
      .then(() => setState('done'))
      .catch((err) => {
        setState('error')
        setError(errorMessage(err))
      })
  }, [token])

  return (
    <div className="auth-page">
      <div className="card form-card auth-card">
        <p className="eyebrow">{t("Email verification")}</p>
        <h1>{state === 'done' ? t("Email verified") : state === 'error' ? t("Verification failed") : t("Verifying…")}</h1>
        <ErrorBanner message={error} />
        {state === 'done' ? (
          <p className="muted">{t("Your email address has been verified.")}</p>
        ) : null}
        <Link to="/settings" className="btn btn-primary">{t("Go to settings")}</Link>
      </div>
    </div>
  )
}

export function NotFoundPage() {
  return (
    <EmptyState title={t("404 — Not found")}>
      <p className="muted">{t("That page does not exist.")}</p>
      <Link to="/" className="btn">{t("Back home")} </Link>
    </EmptyState>
  )
}
