import { t } from './i18n'
import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { Link, NavLink, Outlet, useNavigate, useOutletContext, useParams, useSearchParams } from 'react-router-dom'
import { api, errorMessage } from './api'
import { useAuth } from './auth'
import {
  ActorLink,
  CopyButton,
  EmptyState,
  ErrorBanner,
  LoadingBlock,
  PageHeader,
  PatchView,
  StateBadge,
  SuccessBanner,
  TextBlock,
  VisibilityBadge,
  formatDate,
  timeAgo,
} from './components'
import type {
  BlobResponse,
  Branch,
  CommitDetailResponse,
  CommitSummary,
  FileDiff,
  Issue,
  IssueComment,
  IssueTemplate,
  Label,
  Member,
  Milestone,
  PullDiffResponse,
  PullRequest,
  Release,
  ReleaseAsset,
  Repository,
  Review,
  TreeEntry,
  Webhook,
  WebhookDelivery,
} from './types'

export interface RepoContextValue {
  repo: Repository
  reloadRepo: () => Promise<void>
  canWrite: boolean
  canAdmin: boolean
  role: string
}

export function useRepo(): RepoContextValue {
  return useOutletContext<RepoContextValue>()
}

function repoApi(owner: string, repo: string): string {
  return `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}`
}

function shortSHA(sha: string): string {
  return sha ? sha.slice(0, 8) : ''
}

function formatBytes(size: number): string {
  if (size < 1024) return `${size} B`
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`
  return `${(size / (1024 * 1024)).toFixed(1)} MB`
}

function decodeBranch(raw: string | undefined, fallback: string): string {
  if (!raw) return fallback
  try {
    return decodeURIComponent(raw)
  } catch {
    return raw
  }
}

export function RepoLayout() {
  const { owner = '', repo: repoName = '' } = useParams()
  const { actor } = useAuth()
  const [repo, setRepo] = useState<Repository | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [subscription, setSubscription] = useState({ watching: false, watchers: 0 })
  const [watchBusy, setWatchBusy] = useState(false)
  const [star, setStar] = useState({ starred: false, count: 0 })
  const [starBusy, setStarBusy] = useState(false)

  const load = useCallback(async () => {
    try {
      const data = await api.get<Repository>(repoApi(owner, repoName))
      setRepo(data)
      setError(null)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [owner, repoName])

  useEffect(() => {
    setLoading(true)
    setRepo(null)
    void load()
  }, [load])

  const loadSubscription = useCallback(async () => {
    if (!actor) {
      setSubscription({ watching: false, watchers: 0 })
      return
    }
    try {
      const data = await api.get<{ watching: boolean; watchers: number }>(
        `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repoName)}/subscription`,
      )
      setSubscription({ watching: data.watching, watchers: data.watchers })
    } catch {
      setSubscription({ watching: false, watchers: 0 })
    }
  }, [actor, owner, repoName])

  useEffect(() => {
    void loadSubscription()
  }, [loadSubscription])

  async function toggleWatch() {
    setWatchBusy(true)
    try {
      const path = `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repoName)}/subscription`
      const data = subscription.watching
        ? await api.delete<{ watching: boolean; watchers: number }>(path)
        : await api.put<{ watching: boolean; watchers: number }>(path)
      setSubscription({ watching: data.watching, watchers: data.watchers })
    } catch {
      await loadSubscription()
    } finally {
      setWatchBusy(false)
    }
  }

  const loadStar = useCallback(async () => {
    try {
      const data = await api.get<{ starred: boolean; count: number }>(
        `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repoName)}/star`,
      )
      setStar({ starred: data.starred, count: data.count })
    } catch {
      setStar({ starred: false, count: repo?.stars || 0 })
    }
  }, [owner, repoName, repo?.stars])

  useEffect(() => {
    void loadStar()
  }, [loadStar])

  async function toggleStar() {
    if (!actor) return
    setStarBusy(true)
    try {
      const path = `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repoName)}/star`
      const data = star.starred
        ? await api.delete<{ starred: boolean; count: number }>(path)
        : await api.post<{ starred: boolean; count: number }>(path)
      setStar({ starred: data.starred, count: data.count })
    } catch {
      await loadStar()
    } finally {
      setStarBusy(false)
    }
  }

  if (loading) return <LoadingBlock />
  if (error || !repo) {
    return (
      <EmptyState title={t("Repository not found")}>
        <p className="muted">{error || 'It may be private, or it may not exist.'}</p>
      </EmptyState>
    )
  }

  const role = repo.viewerRole || 'none'
  const canWrite = role === 'owner' || role === 'admin' || role === 'write'
  const canAdmin = role === 'owner' || role === 'admin'
  const base = `/${repo.owner.username}/${repo.name}`

  const context: RepoContextValue = {
    repo,
    reloadRepo: load,
    canWrite,
    canAdmin,
    role,
  }

  return (
    <div>
      <header className="repo-header card">
        <div className="repo-title-row">
          <div className="repo-title">
            <span className="repo-owner">{repo.owner.username}</span>
            <span className="slash">/</span>
            <Link to={base} className="repo-name">
              {repo.name}
            </Link>
            <VisibilityBadge visibility={repo.visibility} />
            {repo.archived ? <span className="badge badge-state-closed">{t("archived")}</span> : null}
          </div>
          <div className="repo-header-actions">
            {actor ? (
              <button type="button" className={star.starred ? 'btn btn-small btn-primary' : 'btn btn-small'} onClick={toggleStar} disabled={starBusy}>
                {star.starred ? t("★ Starred") : t("☆ Star")} · {star.count}
              </button>
            ) : (
              <span className="instance-pill">☆ {star.count}</span>
            )}
            {actor ? (
              <button type="button" className={subscription.watching ? 'btn btn-small' : 'btn btn-small btn-primary'} onClick={toggleWatch} disabled={watchBusy}>
                {subscription.watching ? t("Unwatch") : t("Watch")} · {subscription.watchers}
              </button>
            ) : null}
            <span className="instance-pill">{repo.owner.domain}</span>
          </div>
        </div>
        {repo.description ? <p className="muted">{repo.description}</p> : null}
        {repo.homepageUrl ? <p className="small"><a href={repo.homepageUrl} target="_blank" rel="noreferrer">{t("Homepage ↗")}</a></p> : null}
        {repo.topics && repo.topics.length > 0 ? (
          <div className="topic-list">
            {repo.topics.map((topic) => (
              <Link key={topic} to={`/search?q=${encodeURIComponent(topic)}&type=repositories`} className="badge topic-badge">
                #{topic}
              </Link>
            ))}
          </div>
        ) : null}
        <div className="clone-bar">
          <code>git clone {repo.cloneUrl}</code>
          <CopyButton value={`git clone ${repo.cloneUrl}`} label={t("Copy clone URL")} />
        </div>
        <nav className="repo-tabs" aria-label={t("Repository navigation")}>
          <NavLink to={base} end className={({ isActive }) => (isActive ? 'tab active' : 'tab')}>{t("Overview")} </NavLink>
          <NavLink
            to={`${base}/tree/${encodeURIComponent(repo.defaultBranch)}`}
            className={({ isActive }) => (isActive ? 'tab active' : 'tab')}
          >{t("Code")} </NavLink>
          <NavLink to={`${base}/issues`} className={({ isActive }) => (isActive ? 'tab active' : 'tab')}>{t("Issues")} </NavLink>
          <NavLink to={`${base}/pulls`} className={({ isActive }) => (isActive ? 'tab active' : 'tab')}>{t("Pull requests")} </NavLink>
          <NavLink to={`${base}/compare`} className={({ isActive }) => (isActive ? 'tab active' : 'tab')}>{t("Compare")} </NavLink>
          <NavLink to={`${base}/releases`} className={({ isActive }) => (isActive ? 'tab active' : 'tab')}>{t("Releases")} </NavLink>
          <NavLink to={`${base}/wiki`} className={({ isActive }) => (isActive ? 'tab active' : 'tab')}>{t("Wiki")} </NavLink>
          {canAdmin ? (
            <NavLink to={`${base}/settings`} className={({ isActive }) => (isActive ? 'tab active' : 'tab')}>{t("Settings")} </NavLink>
          ) : null}
        </nav>
      </header>
      <Outlet context={context} />
    </div>
  )
}

export function RepoOverview() {
  const { repo } = useRepo()
  const { actor } = useAuth()
  const navigate = useNavigate()
  const [readme, setReadme] = useState<string | null>(null)
  const [readmeError, setReadmeError] = useState<string | null>(null)
  const [commits, setCommits] = useState<CommitSummary[]>([])
  const [forkBusy, setForkBusy] = useState(false)
  const base = repoApi(repo.owner.username, repo.name)

  async function forkRepository() {
    const name = window.prompt(t('Fork repository name'), `${repo.name}-fork`)
    if (!name) return
    setForkBusy(true)
    try {
      const fork = await api.post<Repository>(`${base}/forks`, { name: name.trim() })
      navigate(`/${fork.owner.username}/${fork.name}`)
    } catch (err) {
      window.alert(errorMessage(err))
    } finally {
      setForkBusy(false)
    }
  }

  useEffect(() => {
    let cancelled = false
    api
      .get<BlobResponse>(`${base}/blob?ref=${encodeURIComponent(repo.defaultBranch)}&path=README.md`)
      .then((data) => {
        if (cancelled) return
        if (data.binary) {
          setReadmeError('README.md is binary and cannot be displayed.')
        } else {
          setReadme(data.content || '')
        }
      })
      .catch(() => {
        if (!cancelled) setReadme(null)
      })
    return () => {
      cancelled = true
    }
  }, [base, repo.defaultBranch])

  useEffect(() => {
    let cancelled = false
    api
      .get<{ commits: CommitSummary[] }>(`${base}/commits?ref=${encodeURIComponent(repo.defaultBranch)}&limit=8`)
      .then((data) => {
        if (!cancelled) setCommits(data.commits || [])
      })
      .catch(() => {
        if (!cancelled) setCommits([])
      })
    return () => {
      cancelled = true
    }
  }, [base, repo.defaultBranch])

  return (
    <div className="overview-grid">
      <div>
        <section className="card">
          <div className="section-head">
            <h2>README.md</h2>
            <Link to={`/${repo.owner.username}/${repo.name}/tree/${encodeURIComponent(repo.defaultBranch)}`} className="btn btn-small">{t("Browse code")} </Link>
          </div>
          {readmeError ? <p className="muted">{readmeError}</p> : null}
          {readme !== null ? (
            <div className="readme-box">
              <TextBlock text={readme} repo={{ owner: repo.owner.username, name: repo.name, branch: repo.defaultBranch }} />
            </div>
          ) : (
            <p className="muted">{t("No README.md found on the default branch.")}</p>
          )}
        </section>
        <section className="card">
          <div className="section-head">
            <h2>{t("Recent commits")}</h2>
            <span className="instance-pill">{repo.defaultBranch}</span>
          </div>
          {commits.length === 0 ? (
            <p className="muted">{t("No commits yet.")}</p>
          ) : (
            <ul className="commit-list">
              {commits.map((commit) => (
                <li key={commit.sha}>
                  <Link to={`/${repo.owner.username}/${repo.name}/commit/${commit.sha}`} className="list-title">
                    {commit.subject}
                  </Link>
                  <div className="muted small">
                    <code>{shortSHA(commit.sha)}</code> · {commit.authorName} · {timeAgo(commit.authorDate)}
                  </div>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
      <aside className="card about-card">
        <h2>{t("About")}</h2>
        <p>{repo.description || 'No description provided.'}</p>
        <dl className="meta-list">
          <div>
            <dt>{t("Owner")}</dt>
            <dd>
              <Link to={`/users/${repo.owner.username}`}>{repo.owner.username}</Link>
            </dd>
          </div>
          <div>
            <dt>{t("Default branch")}</dt>
            <dd>
              <code>{repo.defaultBranch}</code>
            </dd>
          </div>
          <div>
            <dt>{t("Visibility")}</dt>
            <dd>
              <VisibilityBadge visibility={repo.visibility} />
            </dd>
          </div>
          {repo.forkedFrom ? (
            <div>
              <dt>{t("Forked from")}</dt>
              <dd className="mono-wrap">{repo.forkedFrom}</dd>
            </div>
          ) : null}
          <div>
            <dt>{t("Updated")}</dt>
            <dd>{timeAgo(repo.updatedAt)}</dd>
          </div>
        </dl>
        <div className="quick-start">
          <h3>{t("Clone")}</h3>
          <code className="code-block">git clone {repo.cloneUrl}</code>
        </div>
        {actor ? (
          <div className="quick-start">
            <h3>{t("Fork")}</h3>
            <button type="button" className="btn btn-small" onClick={forkRepository} disabled={forkBusy}>
              {forkBusy ? t("Forking…") : t("Fork repository")}
            </button>
          </div>
        ) : null}
      </aside>
    </div>
  )
}

export function RepoTreePage() {
  const { repo, canWrite } = useRepo()
  const params = useParams()
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const branch = decodeBranch(params['*'], repo.defaultBranch) || repo.defaultBranch
  const currentPath = searchParams.get('path') || ''
  const base = repoApi(repo.owner.username, repo.name)
  const [branches, setBranches] = useState<Branch[]>([])
  const [entries, setEntries] = useState<TreeEntry[]>([])
  const [empty, setEmpty] = useState(false)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)

  async function refreshBranches() {
    try {
      const data = await api.get<{ branches: Branch[] }>(`${base}/branches`)
      setBranches(data.branches || [])
    } catch {
      setBranches([])
    }
  }

  useEffect(() => {
    api
      .get<{ branches: Branch[] }>(`${base}/branches`)
      .then((data) => setBranches(data.branches || []))
      .catch(() => setBranches([]))
  }, [base])

  useEffect(() => {
    setLoading(true)
    setError(null)
    const query = new URLSearchParams({ ref: branch })
    if (currentPath) query.set('path', currentPath)
    api
      .get<{ entries: TreeEntry[]; empty?: boolean }>(`${base}/tree?${query.toString()}`)
      .then((data) => {
        setEntries(data.entries || [])
        setEmpty(Boolean(data.empty))
      })
      .catch((err) => setError(errorMessage(err)))
      .finally(() => setLoading(false))
  }, [base, branch, currentPath])

  const repoBase = `/${repo.owner.username}/${repo.name}`
  const segments = currentPath ? currentPath.split('/') : []

  function goToBranch(nextBranch: string) {
    navigate(`${repoBase}/tree/${encodeURIComponent(nextBranch)}`)
  }

  async function createBranch() {
    const name = window.prompt(t('New branch name (branched from ') + branch + ')', branch)
    if (!name || !name.trim()) return
    setError(null)
    try {
      const created = await api.post<{ name: string }>(`${base}/branches`, { name: name.trim(), from: branch })
      await refreshBranches()
      goToBranch(created.name)
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function deleteBranch() {
    if (!window.confirm(t('Delete branch "{branch}"? This cannot be undone.', { branch }))) return
    setError(null)
    try {
      await api.delete(`${base}/branches?name=${encodeURIComponent(branch)}`)
      await refreshBranches()
      goToBranch(repo.defaultBranch)
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  function buildPath(index: number): string {
    return segments.slice(0, index + 1).join('/')
  }

  return (
    <div>
      <div className="tree-toolbar">
        <select value={branch} onChange={(e) => goToBranch(e.target.value)} aria-label={t("Branch")}>
          {branches.length === 0 ? <option value={branch}>{branch}</option> : null}
          {branches.map((b) => (
            <option key={b.name} value={b.name}>
              {b.name}
            </option>
          ))}
        </select>
        {canWrite ? (
          <button type="button" className="btn btn-small" onClick={() => void createBranch()}>{t("New branch")} </button>
        ) : null}
        {canWrite && branch !== repo.defaultBranch ? (
          <button type="button" className="btn btn-small btn-danger" onClick={() => void deleteBranch()}>{t("Delete branch")} </button>
        ) : null}
        <nav className="breadcrumbs" aria-label={t("Breadcrumb")}>
          <Link to={`${repoBase}/tree/${encodeURIComponent(branch)}`}>{repo.name}</Link>
          {segments.map((segment, index) => (
            <span key={`${segment}-${index}`}>
              <span className="slash">/</span>
              <Link to={`${repoBase}/tree/${encodeURIComponent(branch)}?path=${encodeURIComponent(buildPath(index))}`}>
                {segment}
              </Link>
            </span>
          ))}
        </nav>
        <Link to={`${repoBase}/search`} className="btn btn-small">{t("Search code")} </Link>
      </div>

      <ErrorBanner message={error} />
      {loading ? (
        <LoadingBlock />
      ) : empty ? (
        <EmptyState title={t("This repository is empty")}>
          <p className="muted">{t("Push your first commit to get started.")}</p>
          <pre className="code-block">{`git init -b ${repo.defaultBranch}
git remote add origin ${repo.cloneUrl}
git add .
git commit -m "Initial commit"
git push -u origin ${repo.defaultBranch}`}</pre>
        </EmptyState>
      ) : (
        <div className="card table-card">
          {currentPath ? (
            <div className="tree-entry">
              <Link
                to={
                  segments.length > 1
                    ? `${repoBase}/tree/${encodeURIComponent(branch)}?path=${encodeURIComponent(segments.slice(0, -1).join('/'))}`
                    : `${repoBase}/tree/${encodeURIComponent(branch)}`
                }
                className="tree-name"
              >
                ..
              </Link>
            </div>
          ) : null}
          {entries.map((entry) => {
            const isDir = entry.type === 'tree'
            const link = isDir
              ? `${repoBase}/tree/${encodeURIComponent(branch)}?path=${encodeURIComponent(entry.path)}`
              : `${repoBase}/blob/${encodeURIComponent(branch)}?path=${encodeURIComponent(entry.path)}`
            return (
              <div className="tree-entry" key={entry.oid + entry.path}>
                <span className={`file-icon ${isDir ? 'dir' : 'file'}`} aria-hidden="true">
                  {isDir ? '▸' : '·'}
                </span>
                <Link to={link} className="tree-name">
                  {entry.name}
                </Link>
                <span className="muted tree-size">{isDir ? '' : formatBytes(entry.size)}</span>
              </div>
            )
          })}
          {entries.length === 0 ? <div className="empty-state">{t("Directory is empty.")}</div> : null}
        </div>
      )}
    </div>
  )
}

export function RepoBlobPage() {
  const { repo } = useRepo()
  const params = useParams()
  const [searchParams] = useSearchParams()
  const branch = decodeBranch(params['*'], repo.defaultBranch) || repo.defaultBranch
  const path = searchParams.get('path') || ''
  const base = repoApi(repo.owner.username, repo.name)
  const [blob, setBlob] = useState<BlobResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [view, setView] = useState<'code' | 'blame' | 'history'>('code')
  const [blameLines, setBlameLines] = useState<
    Array<{ line: number; sha: string; author: string; authorTime: string; summary: string; content: string }>
  >([])
  const [historyCommits, setHistoryCommits] = useState<CommitSummary[]>([])
  const [extraLoading, setExtraLoading] = useState(false)
  const [extraError, setExtraError] = useState<string | null>(null)

  useEffect(() => {
    setLoading(true)
    setError(null)
    const query = new URLSearchParams({ ref: branch, path })
    api
      .get<BlobResponse>(`${base}/blob?${query.toString()}`)
      .then((data) => setBlob(data))
      .catch((err) => setError(errorMessage(err)))
      .finally(() => setLoading(false))
  }, [base, branch, path])

  useEffect(() => {
    if (view === 'code') return
    setExtraLoading(true)
    setExtraError(null)
    const query = new URLSearchParams({ ref: branch, path })
    if (view === 'blame') {
      api
        .get<{ lines: Array<{ line: number; sha: string; author: string; authorTime: string; summary: string; content: string }> }>(
          `${base}/blob/blame?${query.toString()}`,
        )
        .then((data) => setBlameLines(data.lines || []))
        .catch((err) => setExtraError(errorMessage(err)))
        .finally(() => setExtraLoading(false))
    } else {
      api
        .get<{ commits: CommitSummary[] }>(`${base}/file-history?${query.toString()}&limit=30`)
        .then((data) => setHistoryCommits(data.commits || []))
        .catch((err) => setExtraError(errorMessage(err)))
        .finally(() => setExtraLoading(false))
    }
  }, [base, branch, path, view])

  const repoBase = `/${repo.owner.username}/${repo.name}`
  const segments = path.split('/').filter(Boolean)
  const parentPath = segments.slice(0, -1).join('/')

  return (
    <div>
      <div className="tree-toolbar">
        <nav className="breadcrumbs" aria-label={t("Breadcrumb")}>
          <Link to={`${repoBase}/tree/${encodeURIComponent(branch)}`}>{repo.name}</Link>
          {segments.map((segment, index) => (
            <span key={`${segment}-${index}`}>
              <span className="slash">/</span>
              {index === segments.length - 1 ? (
                <span>{segment}</span>
              ) : (
                <Link
                  to={`${repoBase}/tree/${encodeURIComponent(branch)}?path=${encodeURIComponent(segments.slice(0, index + 1).join('/'))}`}
                >
                  {segment}
                </Link>
              )}
            </span>
          ))}
        </nav>
        <div className="button-row">
          {(['code', 'blame', 'history'] as const).map((value) => (
            <button
              key={value}
              type="button"
              className={view === value ? 'btn btn-small btn-primary' : 'btn btn-small'}
              onClick={() => setView(value)}
            >
              {value}
            </button>
          ))}
          <a
            className="btn btn-small"
            href={`${base}/raw?ref=${encodeURIComponent(branch)}&path=${encodeURIComponent(path)}`}
            target="_blank"
            rel="noreferrer"
          >{t("Raw")} </a>
        </div>
      </div>
      <ErrorBanner message={error || extraError} />
      {view === 'code' ? (
        loading ? (
          <LoadingBlock />
        ) : blob ? (
          <div className="card code-card">
            <div className="code-meta">
              <span className="muted">
                {path} · {formatBytes(blob.size)}
              </span>
              {parentPath ? (
                <Link
                  to={`${repoBase}/tree/${encodeURIComponent(branch)}?path=${encodeURIComponent(parentPath)}`}
                  className="btn btn-small"
                >{t("Parent directory")} </Link>
              ) : null}
            </div>
            {blob.binary ? (
              <EmptyState title={t("Binary file")}>
                <p className="muted">{t("This file cannot be displayed as text. Use Raw to download it.")}</p>
              </EmptyState>
            ) : (
              <pre className="code-view">{blob.content}</pre>
            )}
          </div>
        ) : null
      ) : extraLoading ? (
        <LoadingBlock />
      ) : view === 'blame' ? (
        <div className="card table-card">
          {blameLines.length === 0 ? (
            <div className="empty-state">{t("No blame information.")}</div>
          ) : (
            <div className="blame-list">
              {blameLines.map((line) => (
                <div className="blame-row" key={`${line.sha}-${line.line}`}>
                  <div className="blame-meta">
                    <span className="mono-wrap">{shortSHA(line.sha)}</span>
                    <span>{line.author}</span>
                    <span className="muted small">{formatDate(line.authorTime)}</span>
                  </div>
                  <div className="blame-code">
                    <span className="blame-line-no">{line.line}</span>
                    <code>{line.content}</code>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      ) : (
        <div className="card">
          {historyCommits.length === 0 ? (
            <div className="empty-state">{t("No history for this file.")}</div>
          ) : (
            <ul className="commit-list">
              {historyCommits.map((commit) => (
                <li key={commit.sha}>
                  <Link to={`${repoBase}/commit/${commit.sha}`} className="list-title">
                    {commit.subject}
                  </Link>
                  <div className="muted small">
                    <code>{shortSHA(commit.sha)}</code> · {commit.authorName} · {timeAgo(commit.authorDate)}
                  </div>
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </div>
  )
}

export function ComparePage() {
  const { repo } = useRepo()
  const [searchParams, setSearchParams] = useSearchParams()
  const base = repoApi(repo.owner.username, repo.name)
  const [branches, setBranches] = useState<Branch[]>([])
  const [tags, setTags] = useState<Array<{ name: string }>>([])
  const [baseRef, setBaseRef] = useState(searchParams.get('base') || repo.defaultBranch)
  const [headRef, setHeadRef] = useState(searchParams.get('head') || '')
  const [data, setData] = useState<{
    base: string
    head: string
    baseSha: string
    headSha: string
    mergeBase: string
    commits: CommitSummary[]
    files: FileDiff[]
    patch: string
  } | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    api.get<{ branches: Branch[] }>(`${base}/branches`).then((d) => setBranches(d.branches || [])).catch(() => setBranches([]))
    api.get<{ tags: Array<{ name: string }> }>(`${base}/tags`).then((d) => setTags(d.tags || [])).catch(() => setTags([]))
  }, [base])

  const runCompare = useCallback(async (from: string, to: string) => {
    if (!from.trim() || !to.trim()) return
    setLoading(true)
    setError(null)
    try {
      const query = new URLSearchParams({ base: from.trim(), head: to.trim() })
      const result = await api.get<typeof data>(`${base}/compare?${query.toString()}`)
      setData(result)
    } catch (err) {
      setError(errorMessage(err))
      setData(null)
    } finally {
      setLoading(false)
    }
  }, [base])

  useEffect(() => {
    const from = searchParams.get('base')
    const to = searchParams.get('head')
    if (from && to) {
      setBaseRef(from)
      setHeadRef(to)
      void runCompare(from, to)
    }
  }, [searchParams, runCompare])

  function submit(event: FormEvent) {
    event.preventDefault()
    setSearchParams({ base: baseRef, head: headRef })
  }

  const options = [
    ...branches.map((b) => b.name),
    ...tags.map((t) => t.name),
  ]

  return (
    <div>
      <PageHeader title={t("Compare")} subtitle={t("Compare two branches, tags, or commits")} />
      <form className="card form-card" onSubmit={submit}>
        <div className="form-grid">
          <label>
            <span>{t("Base")}</span>
            <input list="compare-refs" value={baseRef} onChange={(e) => setBaseRef(e.target.value)} required />
          </label>
          <label>
            <span>{t("Head")}</span>
            <input list="compare-refs" value={headRef} onChange={(e) => setHeadRef(e.target.value)} placeholder="feature/branch" required />
          </label>
        </div>
        <datalist id="compare-refs">
          {options.map((name) => <option key={name} value={name} />)}
        </datalist>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={loading}>{loading ? t("Comparing…") : t("Compare")} </button>
        </div>
      </form>
      <ErrorBanner message={error} />
      {data ? (
        <>
          <section className="card">
            <h2>{t("Commits (")}{data.commits.length})</h2>
            {data.commits.length === 0 ? <p className="muted">{t("No commits.")}</p> : (
              <ul className="commit-list">
                {data.commits.map((commit) => (
                  <li key={commit.sha}>
                    <Link to={`/${repo.owner.username}/${repo.name}/commit/${commit.sha}`}><code>{shortSHA(commit.sha)}</code></Link>{' '}
                    <span>{commit.subject}</span>
                    <span className="muted small"> · {commit.authorName}</span>
                  </li>
                ))}
              </ul>
            )}
          </section>
          <section className="card">
            <h2>{t("Files changed")}</h2>
            {data.files.length === 0 ? <p className="muted">{t("No file changes.")}</p> : (
              <ul className="file-list">
                {data.files.map((file) => (
                  <li key={file.path}>
                    <span>{file.path}</span>
                    <span className="diff-stat">
                      <span className="plus">+{file.added}</span> <span className="minus">-{file.deleted}</span>
                    </span>
                  </li>
                ))}
              </ul>
            )}
          </section>
          <section className="card">
            <h2>{t("Patch")}</h2>
            <PatchView patch={data.patch} />
          </section>
        </>
      ) : null}
    </div>
  )
}

export function RepoSearchPage() {
  const { repo } = useRepo()
  const [searchParams, setSearchParams] = useSearchParams()
  const submitted = searchParams.get('q') || ''
  const [query, setQuery] = useState(submitted)
  const [results, setResults] = useState<
    Array<{ path: string; line: number; text: string; kind: 'content' | 'path' }>
  >([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const base = repoApi(repo.owner.username, repo.name)
  const repoBase = `/${repo.owner.username}/${repo.name}`

  useEffect(() => {
    setQuery(submitted)
    if (!submitted.trim()) {
      setResults([])
      return
    }
    setLoading(true)
    setError(null)
    const params = new URLSearchParams({ q: submitted.trim(), ref: repo.defaultBranch, limit: '100' })
    api
      .get<{ results: Array<{ path: string; line: number; text: string; kind: 'content' | 'path' }> }>(
        `${base}/search/code?${params.toString()}`,
      )
      .then((data) => setResults(data.results || []))
      .catch((err) => setError(errorMessage(err)))
      .finally(() => setLoading(false))
  }, [base, repo.defaultBranch, submitted])

  function submit(event: FormEvent) {
    event.preventDefault()
    setSearchParams(query.trim() ? { q: query.trim() } : {})
  }

  return (
    <div>
      <PageHeader title={t("Search code")} subtitle={t('Repository-wide literal search in {repo}', { repo: `${repo.owner.username}/${repo.name}` })} />
      <form className="card inline-form search-bar" onSubmit={submit}>
        <input
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder={t("Search code or filenames…")}
          aria-label={t("Search code")}
          required
        />
        <button type="submit" className="btn btn-primary">{t("Search")} </button>
      </form>
      <ErrorBanner message={error} />
      {!submitted ? (
        <EmptyState title={t("Enter a search term")} />
      ) : loading ? (
        <LoadingBlock />
      ) : results.length === 0 ? (
        <EmptyState title={t("No matches")} />
      ) : (
        <div className="list-card card">
          {results.map((result, index) => (
            <article className="list-row" key={`${result.path}-${result.line}-${index}`}>
              <div className="list-row-main">
                <div className="federation-head">
                  <span className="badge">{result.kind}</span>
                  <Link
                    to={`${repoBase}/blob/${encodeURIComponent(repo.defaultBranch)}?path=${encodeURIComponent(result.path)}`}
                    className="list-title"
                  >
                    {result.path}
                    {result.line > 0 ? `:${result.line}` : ''}
                  </Link>
                </div>
                <code className="search-snippet">{result.text}</code>
              </div>
            </article>
          ))}
        </div>
      )}
    </div>
  )
}

export function CommitPage() {
  const { repo } = useRepo()
  const { sha = '' } = useParams()
  const base = repoApi(repo.owner.username, repo.name)
  const [data, setData] = useState<CommitDetailResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    setLoading(true)
    setError(null)
    api
      .get<CommitDetailResponse>(`${base}/commits/${encodeURIComponent(sha)}`)
      .then(setData)
      .catch((err) => setError(errorMessage(err)))
      .finally(() => setLoading(false))
  }, [base, sha])

  if (loading) return <LoadingBlock />
  if (error) return <ErrorBanner message={error} />
  if (!data) return <EmptyState title={t("Commit not found")} />

  const { commit, patch, files } = data
  const repoBase = `/${repo.owner.username}/${repo.name}`
  return (
    <div>
      <PageHeader
        title={commit.subject}
        subtitle={
          <span>
            <code>{shortSHA(commit.sha)}</code> · {commit.authorName} · {formatDate(commit.authorDate)}
          </span>
        }
      />
      <section className="card commit-card">
        <div className="commit-message">{commit.message}</div>
        <dl className="meta-list">
          <div>
            <dt>{t("Author")}</dt>
            <dd>
              {commit.authorName} &lt;{commit.authorEmail}&gt;
            </dd>
          </div>
          <div>
            <dt>{t("Commit")}</dt>
            <dd>
              <code>{commit.sha}</code>
            </dd>
          </div>
          <div>
            <dt>{t("Parents")}</dt>
            <dd>
              {commit.parents && commit.parents.length > 0 ? (
                commit.parents.map((parent) => (
                  <Link key={parent} to={`${repoBase}/commit/${parent}`} className="pill-link">
                    {shortSHA(parent)}
                  </Link>
                ))
              ) : (
                <span className="muted">{t("root commit")}</span>
              )}
            </dd>
          </div>
          {data.signature ? (
            <div>
              <dt>{t("Signature")}</dt>
              <dd>
                <span className="badge">{data.signature.status}</span>
                {data.signature.signer ? <span className="muted small"> · {data.signature.signer}</span> : null}
              </dd>
            </div>
          ) : null}
        </dl>
      </section>
      {files.length > 0 ? (
        <section className="card">
          <h2>{t("Files changed")}</h2>
          <ul className="file-list">
            {files.map((file) => (
              <li key={file.path}>
                <span>{file.path}</span>
                <span className="diff-stat">
                  <span className="plus">+{file.added}</span> <span className="minus">-{file.deleted}</span>
                </span>
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      <section className="card">
        <h2>{t("Patch")}</h2>
        <PatchView patch={patch} />
      </section>
    </div>
  )
}

export function IssuesPage() {
  const { repo } = useRepo()
  const { actor } = useAuth()
  const navigate = useNavigate()
  const base = repoApi(repo.owner.username, repo.name)
  const [stateFilter, setStateFilter] = useState<'open' | 'closed' | 'all'>('open')
  const [issues, setIssues] = useState<Issue[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [showNew, setShowNew] = useState(false)
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const [templates, setTemplates] = useState<IssueTemplate[]>([])
  const [selectedTemplate, setSelectedTemplate] = useState('')
  const [busy, setBusy] = useState(false)
  const [labelFilter, setLabelFilter] = useState('')
  const [assigneeFilter, setAssigneeFilter] = useState('')
  const [authorFilter, setAuthorFilter] = useState('')
  const [milestoneFilter, setMilestoneFilter] = useState('')
  const [textFilter, setTextFilter] = useState('')
  const [labels, setLabels] = useState<Label[]>([])
  const [milestones, setMilestones] = useState<Milestone[]>([])
  const [loadingMore, setLoadingMore] = useState(false)
  const [hasMore, setHasMore] = useState(false)
  const pageSize = 30

  const buildIssueQuery = useCallback((offset: number) => {
    const params = new URLSearchParams()
    if (stateFilter !== 'all') params.set('state', stateFilter)
    if (labelFilter) params.set('label', labelFilter)
    if (assigneeFilter.trim()) params.set('assignee', assigneeFilter.trim())
    if (authorFilter.trim()) params.set('author', authorFilter.trim())
    if (milestoneFilter) params.set('milestone', milestoneFilter)
    if (textFilter.trim()) params.set('q', textFilter.trim())
    params.set('limit', String(pageSize))
    if (offset > 0) params.set('offset', String(offset))
    return `?${params.toString()}`
  }, [stateFilter, labelFilter, assigneeFilter, authorFilter, milestoneFilter, textFilter])

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const data = await api.get<{ issues: Issue[] }>(`${base}/issues${buildIssueQuery(0)}`)
      const list = data.issues || []
      setIssues(list)
      setHasMore(list.length === pageSize)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [base, buildIssueQuery])

  async function loadMoreIssues() {
    setLoadingMore(true)
    setError(null)
    try {
      const data = await api.get<{ issues: Issue[] }>(`${base}/issues${buildIssueQuery(issues.length)}`)
      const list = data.issues || []
      setIssues((current) => [...current, ...list])
      setHasMore(list.length === pageSize)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoadingMore(false)
    }
  }

  useEffect(() => {
    api.get<{ labels: Label[] }>(`${base}/labels`).then((d) => setLabels(d.labels || [])).catch(() => setLabels([]))
    api.get<{ milestones: Milestone[] }>(`${base}/milestones`).then((d) => setMilestones(d.milestones || [])).catch(() => setMilestones([]))
  }, [base])

  useEffect(() => {
    void load()
  }, [load])

  useEffect(() => {
    if (!actor) return
    api
      .get<{ templates: IssueTemplate[] }>(`${base}/issue-templates`)
      .then((data) => setTemplates(data.templates || []))
      .catch(() => setTemplates([]))
  }, [base, actor])

  function applyTemplate(templateId: string) {
    setSelectedTemplate(templateId)
    const template = templates.find((t) => t.id === templateId)
    if (template) {
      setTitle(template.title)
      setBody(template.body)
    }
  }

  async function createIssue(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const created = await api.post<Issue>(`${base}/issues`, { title, body })
      navigate(`/${repo.owner.username}/${repo.name}/issues/${created.number}`)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div>
      <PageHeader
        title={t("Issues")}
        subtitle={t('{n} shown · {repo}', { n: issues.length, repo: `${repo.owner.username}/${repo.name}` })}
        actions={
          actor ? (
            <button type="button" className="btn btn-primary" onClick={() => setShowNew((v) => !v)}>
              {showNew ? t("Close") : t("New issue")}
            </button>
          ) : null
        }
      />
      {showNew ? (
        <form className="card form-card" onSubmit={createIssue}>
          <h2>{t("Open a new issue")}</h2>
          <ErrorBanner message={error} />
          {templates.length > 0 ? (
            <label>
              <span>{t("Template")}</span>
              <select value={selectedTemplate} onChange={(e) => applyTemplate(e.target.value)}>
                <option value="">{t("Start from scratch")}</option>
                {templates.map((template) => (
                  <option key={template.id} value={template.id}>
                    {template.name}
                  </option>
                ))}
              </select>
            </label>
          ) : null}
          <label>
            <span>{t("Title")}</span>
            <input value={title} onChange={(e) => setTitle(e.target.value)} maxLength={200} required />
          </label>
          <label>
            <span>{t("Description")}</span>
            <textarea value={body} onChange={(e) => setBody(e.target.value)} rows={5} />
          </label>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={busy}>
              {busy ? t("Creating…") : t("Create issue")}
            </button>
            <button type="button" className="btn" onClick={() => setShowNew(false)}>{t("Cancel")} </button>
          </div>
        </form>
      ) : null}
      <div className="filter-row">
        {(['open', 'closed', 'all'] as const).map((value) => (
          <button
            key={value}
            type="button"
            className={stateFilter === value ? 'chip active' : 'chip'}
            onClick={() => setStateFilter(value)}
          >
            {value}
          </button>
        ))}
      </div>
      <form
        className="card form-card filter-form"
        onSubmit={(event) => {
          event.preventDefault()
          void load()
        }}
      >
        <div className="form-grid">
          <label>
            <span>{t("Search")}</span>
            <input value={textFilter} onChange={(e) => setTextFilter(e.target.value)} placeholder={t("Title or body…")} />
          </label>
          <label>
            <span>{t("Label")}</span>
            <select value={labelFilter} onChange={(e) => setLabelFilter(e.target.value)}>
              <option value="">{t("Any label")}</option>
              {labels.map((label) => (
                <option key={label.id} value={label.name}>{label.name}</option>
              ))}
            </select>
          </label>
          <label>
            <span>{t("Assignee")}</span>
            <input value={assigneeFilter} onChange={(e) => setAssigneeFilter(e.target.value)} placeholder="username" />
          </label>
          <label>
            <span>{t("Author")}</span>
            <input value={authorFilter} onChange={(e) => setAuthorFilter(e.target.value)} placeholder="username" />
          </label>
          <label>
            <span>{t("Milestone")}</span>
            <select value={milestoneFilter} onChange={(e) => setMilestoneFilter(e.target.value)}>
              <option value="">{t("Any milestone")}</option>
              {milestones.map((milestone) => (
                <option key={milestone.id} value={milestone.title}>#{milestone.number} {milestone.title}</option>
              ))}
            </select>
          </label>
        </div>
        <div className="form-actions">
          <button type="submit" className="btn btn-small btn-primary">{t("Apply filters")} </button>
          <button
            type="button"
            className="btn btn-small"
            onClick={() => {
              setLabelFilter('')
              setAssigneeFilter('')
              setAuthorFilter('')
              setMilestoneFilter('')
              setTextFilter('')
            }}
          >{t("Clear filters")} </button>
        </div>
      </form>
      {error && !showNew ? <ErrorBanner message={error} /> : null}
      {loading ? (
        <LoadingBlock />
      ) : issues.length === 0 ? (
        <EmptyState title={t("No issues")}>
          <p className="muted">{t("Nothing matches this filter.")}</p>
        </EmptyState>
      ) : (
        <div className="list-card card">
          {issues.map((issue) => (
            <article className="list-row" key={issue.id}>
              <StateBadge state={issue.state} />
              <div className="list-row-main">
                <Link to={`/${repo.owner.username}/${repo.name}/issues/${issue.number}`} className="list-title">
                  {issue.title}
                </Link>
                <div className="muted small">
                  #{issue.number} {t("opened")} {timeAgo(issue.createdAt)} {t("by")} <ActorLink uri={issue.author} />
                </div>
              </div>
              <div className="issue-labels">
                {issue.labels?.map((label) => (
                  <span key={label.id} className="label-chip" style={{ borderColor: `#${label.color}` }}>
                    {label.name}
                  </span>
                ))}
              </div>
            </article>
          ))}
          {hasMore ? (
            <div className="form-actions">
              <button type="button" className="btn" onClick={() => void loadMoreIssues()} disabled={loadingMore}>
                {loadingMore ? t("Loading…") : t("Load more")}
              </button>
            </div>
          ) : null}
        </div>
      )}
    </div>
  )
}

export function IssueDetailPage() {
  const { repo, canWrite } = useRepo()
  const { actor } = useAuth()
  const { number = '' } = useParams()
  const base = repoApi(repo.owner.username, repo.name)
  const [issue, setIssue] = useState<Issue | null>(null)
  const [labels, setLabels] = useState<Label[]>([])
  const [milestones, setMilestones] = useState<Milestone[]>([])
  const [selectedMilestone, setSelectedMilestone] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [commentBody, setCommentBody] = useState('')
  const [busy, setBusy] = useState(false)
  const [selectedLabel, setSelectedLabel] = useState('')
  const [assignee, setAssignee] = useState('')
  const [editingIssue, setEditingIssue] = useState(false)
  const [editTitle, setEditTitle] = useState('')
  const [editBody, setEditBody] = useState('')
  const [editingCommentId, setEditingCommentId] = useState<string | null>(null)
  const [editCommentBody, setEditCommentBody] = useState('')

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const data = await api.get<Issue>(`${base}/issues/${number}`)
      setIssue(data)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [base, number])

  useEffect(() => {
    void load()
  }, [load])

  useEffect(() => {
    if (!canWrite) return
    api
      .get<{ labels: Label[] }>(`${base}/labels`)
      .then((data) => setLabels(data.labels || []))
      .catch(() => setLabels([]))
    api
      .get<{ milestones: Milestone[] }>(`${base}/milestones`)
      .then((data) => setMilestones(data.milestones || []))
      .catch(() => setMilestones([]))
  }, [base, canWrite])

  useEffect(() => {
    setSelectedMilestone(issue?.milestone?.id || '')
  }, [issue?.milestone?.id])

  if (loading) return <LoadingBlock />
  if (error) return <ErrorBanner message={error} />
  if (!issue) return <EmptyState title={t("Issue not found")} />

  const canEdit = Boolean(actor && (canWrite || actor.uri === issue.author))

  async function addComment(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await api.post<IssueComment>(`${base}/issues/${number}/comments`, { body: commentBody })
      setCommentBody('')
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function saveIssueEdit(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await api.patch<Issue>(`${base}/issues/${number}`, { title: editTitle, body: editBody })
      setEditingIssue(false)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function deleteIssue() {
    if (!window.confirm(t('Delete issue #{number}?', { number: issue?.number || '' }))) return
    setBusy(true)
    setError(null)
    try {
      await api.delete(`${base}/issues/${number}`)
      window.location.href = `/${repo.owner.username}/${repo.name}/issues`
    } catch (err) {
      setError(errorMessage(err))
      setBusy(false)
    }
  }

  async function saveCommentEdit(event: FormEvent, commentId: string) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await api.patch(`${base}/issues/${number}/comments/${encodeURIComponent(commentId)}`, { body: editCommentBody })
      setEditingCommentId(null)
      setEditCommentBody('')
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function deleteComment(commentId: string) {
    if (!window.confirm(t("Delete this comment?"))) return
    setBusy(true)
    setError(null)
    try {
      await api.delete(`${base}/issues/${number}/comments/${encodeURIComponent(commentId)}`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function toggleState() {
    if (!issue) return
    setBusy(true)
    setError(null)
    try {
      await api.patch<Issue>(`${base}/issues/${number}`, { state: issue.state === 'open' ? 'closed' : 'open' })
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function addLabel() {
    if (!selectedLabel) return
    setBusy(true)
    setError(null)
    try {
      await api.post(`${base}/issues/${number}/labels`, { labelId: selectedLabel })
      setSelectedLabel('')
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function removeLabel(labelId: string) {
    setBusy(true)
    setError(null)
    try {
      await api.delete(`${base}/issues/${number}/labels/${labelId}`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function updateMilestone() {
    setBusy(true)
    setError(null)
    try {
      await api.post<Issue>(`${base}/issues/${number}/milestone`, { milestoneId: selectedMilestone })
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function addAssignee(event: FormEvent) {
    event.preventDefault()
    if (!assignee.trim()) return
    setBusy(true)
    setError(null)
    try {
      await api.post(`${base}/issues/${number}/assignees`, { username: assignee.trim() })
      setAssignee('')
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function removeAssignee(username: string) {
    setBusy(true)
    setError(null)
    try {
      await api.delete(`${base}/issues/${number}/assignees/${encodeURIComponent(username)}`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  const presentLabels = new Set(issue.labels.map((l) => l.id))

  return (
    <div>
      <PageHeader
        title={
          <span>
            {issue.title} <span className="muted">#{issue.number}</span>
          </span>
        }
        subtitle={
          <span>
            <StateBadge state={issue.state} /> {t("opened")} {formatDate(issue.createdAt)} {t("by")} <ActorLink uri={issue.author} />
          </span>
        }
        actions={
          canEdit ? (
            <div className="button-row">
              <button
                type="button"
                className="btn"
                onClick={() => {
                  setEditTitle(issue.title)
                  setEditBody(issue.body)
                  setEditingIssue((v) => !v)
                }}
                disabled={busy}
              >{editingIssue ? t("Cancel") : t("Edit issue")} </button>
              <button type="button" className={issue.state === 'open' ? 'btn btn-danger' : 'btn btn-primary'} onClick={toggleState} disabled={busy}>
                {issue.state === 'open' ? t("Close issue") : t("Reopen issue")}
              </button>
              <button type="button" className="btn btn-danger" onClick={deleteIssue} disabled={busy}>{t("Delete issue")} </button>
            </div>
          ) : null
        }
      />
      <ErrorBanner message={error} />
      <div className="issue-layout">
        <div>
          <section className="card">
            {editingIssue ? (
              <form className="form-stack" onSubmit={saveIssueEdit}>
                <label>
                  <span>{t("Title")}</span>
                  <input value={editTitle} onChange={(e) => setEditTitle(e.target.value)} required maxLength={200} />
                </label>
                <label>
                  <span>{t("Description")}</span>
                  <textarea value={editBody} onChange={(e) => setEditBody(e.target.value)} rows={6} />
                </label>
                <div className="form-actions">
                  <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? t("Saving…") : t("Save issue")} </button>
                  <button type="button" className="btn" onClick={() => setEditingIssue(false)}>{t("Cancel")} </button>
                </div>
              </form>
            ) : (
              <div className="issue-body">
                <ActorLink uri={issue.author} /> <span className="muted small">{t("commented")} {timeAgo(issue.createdAt)}</span>
                <TextBlock text={issue.body} />
              </div>
            )}
          </section>
          {issue.comments && issue.comments.length > 0 ? (
            <section className="card">
              <h2>{t('{n} comments', { n: issue.comments.length })}</h2>
              <div className="comment-list">
                {issue.comments.map((comment) => (
                  <article key={comment.id} className="comment-item">
                    <div className="comment-head">
                      <ActorLink uri={comment.author} /> <span className="muted small">{timeAgo(comment.createdAt)}</span>
                      {actor && (actor.uri === comment.author || canWrite) ? (
                        <span className="button-row">
                          <button
                            type="button"
                            className="btn btn-small"
                            onClick={() => {
                              setEditingCommentId(comment.id)
                              setEditCommentBody(comment.body)
                            }}
                          >{t("Edit")} </button>
                          <button type="button" className="btn btn-small btn-danger" onClick={() => void deleteComment(comment.id)}>{t("Delete")} </button>
                        </span>
                      ) : null}
                    </div>
                    {editingCommentId === comment.id ? (
                      <form className="form-stack" onSubmit={(event) => void saveCommentEdit(event, comment.id)}>
                        <textarea value={editCommentBody} onChange={(e) => setEditCommentBody(e.target.value)} rows={3} required />
                        <div className="form-actions">
                          <button type="submit" className="btn btn-primary btn-small" disabled={busy}>{t("Save")} </button>
                          <button type="button" className="btn btn-small" onClick={() => setEditingCommentId(null)}>{t("Cancel")} </button>
                        </div>
                      </form>
                    ) : (
                      <TextBlock text={comment.body} />
                    )}
                  </article>
                ))}
              </div>
            </section>
          ) : null}
          {actor ? (
            <form className="card form-card" onSubmit={addComment}>
              <h2>{t("Add a comment")}</h2>
              <label>
                <span>{t("Comment")}</span>
                <textarea value={commentBody} onChange={(e) => setCommentBody(e.target.value)} rows={4} required />
              </label>
              <div className="form-actions">
                <button type="submit" className="btn btn-primary" disabled={busy}>
                  {busy ? t("Posting…") : t("Post comment")}
                </button>
              </div>
            </form>
          ) : (
            <p className="muted">
              <Link to="/login">{t("Sign in")}</Link> {t("to comment.")} </p>
          )}
        </div>
        <aside className="issue-sidebar">
          <section className="card">
            <h3>{t("Milestone")}</h3>
            {issue.milestone ? (
              <div className="milestone-current">
                <strong>{issue.milestone.title}</strong> <span className="muted small">#{issue.milestone.number}</span>
                <div className="muted small">
                  {issue.milestone.state}
                  {issue.milestone.dueOn ? ` · due ${issue.milestone.dueOn}` : ''}
                </div>
              </div>
            ) : (
              <span className="muted small">{t("No milestone")}</span>
            )}
            {canWrite ? (
              <div className="inline-form">
                <select value={selectedMilestone} onChange={(e) => setSelectedMilestone(e.target.value)} aria-label={t("Select milestone")}>
                  <option value="">{t("No milestone")}</option>
                  {milestones
                    .filter((milestone) => milestone.state === 'open' || milestone.id === issue.milestone?.id)
                    .map((milestone) => (
                      <option key={milestone.id} value={milestone.id}>
                        #{milestone.number} {milestone.title}
                      </option>
                    ))}
                </select>
                <button type="button" className="btn btn-small" onClick={updateMilestone} disabled={busy}>{t("Set")} </button>
              </div>
            ) : null}
          </section>
          <section className="card">
            <h3>{t("Labels")}</h3>
            <div className="issue-labels">
              {issue.labels.length === 0 ? <span className="muted small">{t("None")}</span> : null}
              {issue.labels.map((label) => (
                <span key={label.id} className="label-chip" style={{ borderColor: `#${label.color}` }}>
                  {label.name}
                  {canWrite ? (
                    <button type="button" className="chip-remove" aria-label={`Remove ${label.name}`} onClick={() => removeLabel(label.id)}>
                      ×
                    </button>
                  ) : null}
                </span>
              ))}
            </div>
            {canWrite ? (
              <div className="inline-form">
                <select value={selectedLabel} onChange={(e) => setSelectedLabel(e.target.value)} aria-label={t("Select label")}>
                  <option value="">{t("Add label…")}</option>
                  {labels
                    .filter((label) => !presentLabels.has(label.id))
                    .map((label) => (
                      <option key={label.id} value={label.id}>
                        {label.name}
                      </option>
                    ))}
                </select>
                <button type="button" className="btn btn-small" onClick={addLabel} disabled={!selectedLabel || busy}>{t("Add")} </button>
              </div>
            ) : null}
          </section>
          <section className="card">
            <h3>{t("Assignees")}</h3>
            <div className="assignee-list">
              {issue.assignees.length === 0 ? <span className="muted small">{t("Unassigned")}</span> : null}
              {issue.assignees.map((uri) => (
                <span key={uri} className="assignee-chip">
                  <ActorLink uri={uri} />
                  {canWrite ? (
                    <button type="button" className="chip-remove" aria-label={t("Remove assignee")} onClick={() => removeAssignee(uri.split('/').pop() || '')}>
                      ×
                    </button>
                  ) : null}
                </span>
              ))}
            </div>
            {canWrite ? (
              <form className="inline-form" onSubmit={addAssignee}>
                <input value={assignee} onChange={(e) => setAssignee(e.target.value)} placeholder="username" />
                <button type="submit" className="btn btn-small" disabled={busy}>{t("Assign")} </button>
              </form>
            ) : null}
          </section>
        </aside>
      </div>
    </div>
  )
}

export function PullsPage() {
  const { repo } = useRepo()
  const { actor } = useAuth()
  const navigate = useNavigate()
  const base = repoApi(repo.owner.username, repo.name)
  const [stateFilter, setStateFilter] = useState<'open' | 'closed' | 'merged' | 'all'>('open')
  const [pulls, setPulls] = useState<PullRequest[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [showNew, setShowNew] = useState(false)
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const [sourceRef, setSourceRef] = useState('')
  const [targetRef, setTargetRef] = useState(repo.defaultBranch)
  const [sourceRepository, setSourceRepository] = useState('')
  const [confirmPublish, setConfirmPublish] = useState(false)
  const [draft, setDraft] = useState(false)
  const [busy, setBusy] = useState(false)
  const [labelFilter, setLabelFilter] = useState('')
  const [assigneeFilter, setAssigneeFilter] = useState('')
  const [authorFilter, setAuthorFilter] = useState('')
  const [milestoneFilter, setMilestoneFilter] = useState('')
  const [textFilter, setTextFilter] = useState('')
  const [labels, setLabels] = useState<Label[]>([])
  const [milestones, setMilestones] = useState<Milestone[]>([])
  const [mergeQueue, setMergeQueue] = useState<Array<{ pullRequestId: string; number: number; position: number; method: string; state: string }>>([])
  const [loadingMore, setLoadingMore] = useState(false)
  const [hasMore, setHasMore] = useState(false)
  const pageSize = 30

  const buildPullQuery = useCallback((offset: number) => {
    const params = new URLSearchParams()
    if (stateFilter !== 'all') params.set('state', stateFilter)
    if (labelFilter) params.set('label', labelFilter)
    if (assigneeFilter.trim()) params.set('assignee', assigneeFilter.trim())
    if (authorFilter.trim()) params.set('author', authorFilter.trim())
    if (milestoneFilter) params.set('milestone', milestoneFilter)
    if (textFilter.trim()) params.set('q', textFilter.trim())
    params.set('limit', String(pageSize))
    if (offset > 0) params.set('offset', String(offset))
    return `?${params.toString()}`
  }, [stateFilter, labelFilter, assigneeFilter, authorFilter, milestoneFilter, textFilter])

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const [data, queueData] = await Promise.all([
        api.get<{ pulls: PullRequest[] }>(`${base}/pulls${buildPullQuery(0)}`),
        api.get<{ entries: Array<{ pullRequestId: string; number: number; position: number; method: string; state: string }> }>(`${base}/merge-queue`).catch(() => ({ entries: [] })),
      ])
      const list = data.pulls || []
      setPulls(list)
      setHasMore(list.length === pageSize)
      setMergeQueue(queueData.entries || [])
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [base, buildPullQuery])

  async function loadMorePulls() {
    setLoadingMore(true)
    setError(null)
    try {
      const data = await api.get<{ pulls: PullRequest[] }>(`${base}/pulls${buildPullQuery(pulls.length)}`)
      const list = data.pulls || []
      setPulls((current) => [...current, ...list])
      setHasMore(list.length === pageSize)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoadingMore(false)
    }
  }

  useEffect(() => {
    api.get<{ labels: Label[] }>(`${base}/labels`).then((d) => setLabels(d.labels || [])).catch(() => setLabels([]))
    api.get<{ milestones: Milestone[] }>(`${base}/milestones`).then((d) => setMilestones(d.milestones || [])).catch(() => setMilestones([]))
  }, [base])

  useEffect(() => {
    void load()
  }, [load])

  async function createPull(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const created = await api.post<PullRequest>(`${base}/pulls`, {
        title,
        body,
        sourceRef,
        targetRef,
        sourceRepository: sourceRepository.trim(),
        confirmPublish,
        draft,
      })
      navigate(`/${repo.owner.username}/${repo.name}/pulls/${created.number}`)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div>
      <PageHeader
        title={t("Pull requests")}
        subtitle={t('{n} shown · {repo}', { n: pulls.length, repo: `${repo.owner.username}/${repo.name}` })}
        actions={
          actor ? (
            <button type="button" className="btn btn-primary" onClick={() => setShowNew((v) => !v)}>
              {showNew ? t("Close") : t("New pull request")}
            </button>
          ) : null
        }
      />
      {showNew ? (
        <form className="card form-card" onSubmit={createPull}>
          <h2>{t("Open a pull request")}</h2>
          <ErrorBanner message={error} />
          <label>
            <span>{t("Title")}</span>
            <input value={title} onChange={(e) => setTitle(e.target.value)} maxLength={200} required />
          </label>
          <label>
            <span>{t("Description")}</span>
            <textarea value={body} onChange={(e) => setBody(e.target.value)} rows={4} />
          </label>
          <div className="form-grid">
            <label>
              <span>{t("Source branch")}</span>
              <input value={sourceRef} onChange={(e) => setSourceRef(e.target.value)} placeholder="feature/my-change" required />
            </label>
            <label>
              <span>{t("Target branch")}</span>
              <input value={targetRef} onChange={(e) => setTargetRef(e.target.value)} required />
            </label>
          </div>
          <label>
            <span>{t("Source repository (optional)")}</span>
            <input
              value={sourceRepository}
              onChange={(e) => setSourceRepository(e.target.value)}
              placeholder={`${repo.owner.username}/${repo.name} (or owner/fork)`}
            />
          </label>
          <label className="checkbox-row">
            <input type="checkbox" checked={draft} onChange={(e) => setDraft(e.target.checked)} />
            <span>{t("Create as draft (cannot be merged until marked ready)")}</span>
          </label>
          <label className="checkbox-row">
            <input type="checkbox" checked={confirmPublish} onChange={(e) => setConfirmPublish(e.target.checked)} />
            <span>{t("I understand that commits from a private source repository become visible in a public target repository and this cannot be undone after merging.")} </span>
          </label>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={busy}>
              {busy ? t("Opening…") : t("Create pull request")}
            </button>
            <button type="button" className="btn" onClick={() => setShowNew(false)}>{t("Cancel")} </button>
          </div>
        </form>
      ) : null}
      <div className="filter-row">
        {(['open', 'closed', 'merged', 'all'] as const).map((value) => (
          <button
            key={value}
            type="button"
            className={stateFilter === value ? 'chip active' : 'chip'}
            onClick={() => setStateFilter(value)}
          >
            {value}
          </button>
        ))}
      </div>
      <form
        className="card form-card filter-form"
        onSubmit={(event) => {
          event.preventDefault()
          void load()
        }}
      >
        <div className="form-grid">
          <label>
            <span>{t("Search")}</span>
            <input value={textFilter} onChange={(e) => setTextFilter(e.target.value)} placeholder={t("Title or body…")} />
          </label>
          <label>
            <span>{t("Label")}</span>
            <select value={labelFilter} onChange={(e) => setLabelFilter(e.target.value)}>
              <option value="">{t("Any label")}</option>
              {labels.map((label) => (
                <option key={label.id} value={label.name}>{label.name}</option>
              ))}
            </select>
          </label>
          <label>
            <span>{t("Assignee")}</span>
            <input value={assigneeFilter} onChange={(e) => setAssigneeFilter(e.target.value)} placeholder="username" />
          </label>
          <label>
            <span>{t("Author")}</span>
            <input value={authorFilter} onChange={(e) => setAuthorFilter(e.target.value)} placeholder="username" />
          </label>
          <label>
            <span>{t("Milestone")}</span>
            <select value={milestoneFilter} onChange={(e) => setMilestoneFilter(e.target.value)}>
              <option value="">{t("Any milestone")}</option>
              {milestones.map((milestone) => (
                <option key={milestone.id} value={milestone.title}>#{milestone.number} {milestone.title}</option>
              ))}
            </select>
          </label>
        </div>
        <div className="form-actions">
          <button type="submit" className="btn btn-small btn-primary">{t("Apply filters")} </button>
          <button
            type="button"
            className="btn btn-small"
            onClick={() => {
              setLabelFilter('')
              setAssigneeFilter('')
              setAuthorFilter('')
              setMilestoneFilter('')
              setTextFilter('')
            }}
          >{t("Clear filters")} </button>
        </div>
      </form>
      {error && !showNew ? <ErrorBanner message={error} /> : null}
      {mergeQueue.length > 0 ? (
        <section className="card">
          <h2>{t("Merge queue")}</h2>
          <ol className="commit-list">
            {mergeQueue.map((entry) => (
              <li key={entry.pullRequestId}>
                <Link to={`/${repo.owner.username}/${repo.name}/pulls/${entry.number}`}>#{entry.number}</Link>
                <span className="muted small"> · {entry.method} · {entry.state}</span>
              </li>
            ))}
          </ol>
        </section>
      ) : null}
      {loading ? (
        <LoadingBlock />
      ) : pulls.length === 0 ? (
        <EmptyState title={t("No pull requests")}>
          <p className="muted">{t("Nothing matches this filter.")}</p>
        </EmptyState>
      ) : (
        <div className="list-card card">
          {pulls.map((pr) => (
            <article className="list-row" key={pr.id}>
              <StateBadge state={pr.state} />
              {pr.draft ? <span className="badge badge-state-draft">{t("draft")}</span> : null}
              <div className="list-row-main">
                <Link to={`/${repo.owner.username}/${repo.name}/pulls/${pr.number}`} className="list-title">
                  {pr.title}
                </Link>
                <div className="muted small">
                  #{pr.number} · <code>{pr.sourceRef}</code> → <code>{pr.targetRef}</code> {t("· opened")} {timeAgo(pr.createdAt)} {t("by")}{' '}
                  <ActorLink uri={pr.author} />
                </div>
              </div>
            </article>
          ))}
          {hasMore ? (
            <div className="form-actions">
              <button type="button" className="btn" onClick={() => void loadMorePulls()} disabled={loadingMore}>
                {loadingMore ? t("Loading…") : t("Load more")}
              </button>
            </div>
          ) : null}
        </div>
      )}
    </div>
  )
}

export function PullDetailPage() {
  const { repo, canWrite } = useRepo()
  const { actor } = useAuth()
  const { number = '' } = useParams()
  const base = repoApi(repo.owner.username, repo.name)
  const [pr, setPr] = useState<PullRequest | null>(null)
  const [diff, setDiff] = useState<PullDiffResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [reviewState, setReviewState] = useState<'approved' | 'changes_requested' | 'commented'>('commented')
  const [reviewBody, setReviewBody] = useState('')
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState<string | null>(null)
  const [mergeMethod, setMergeMethod] = useState<'merge' | 'squash' | 'rebase'>('merge')
  const [commentBody, setCommentBody] = useState('')
  const [commentPath, setCommentPath] = useState('')
  const [commentLine, setCommentLine] = useState('')
  const [commentBusy, setCommentBusy] = useState(false)
  const [queued, setQueued] = useState(false)
  const [editingPR, setEditingPR] = useState(false)
  const [editTitle, setEditTitle] = useState('')
  const [editBody, setEditBody] = useState('')
  const [editDraft, setEditDraft] = useState(false)
  const [editingCommentId, setEditingCommentId] = useState<string | null>(null)
  const [editCommentBody, setEditCommentBody] = useState('')
  const [repoLabels, setRepoLabels] = useState<Label[]>([])
  const [repoMilestones, setRepoMilestones] = useState<Milestone[]>([])
  const [selectedLabel, setSelectedLabel] = useState('')
  const [assignee, setAssignee] = useState('')
  const [selectedMilestone, setSelectedMilestone] = useState('')

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const [prData, diffData, queueData] = await Promise.all([
        api.get<PullRequest>(`${base}/pulls/${number}`),
        api.get<PullDiffResponse>(`${base}/pulls/${number}/diff`),
        api.get<{ entries: Array<{ pullRequestId: string }> }>(`${base}/merge-queue`),
      ])
      setPr(prData)
      setDiff(diffData)
      setQueued((queueData.entries || []).some((entry) => entry.pullRequestId === prData.id))
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [base, number])

  useEffect(() => {
    void load()
  }, [load])

  useEffect(() => {
    if (!canWrite) return
    api.get<{ labels: Label[] }>(`${base}/labels`).then((data) => setRepoLabels(data.labels || [])).catch(() => setRepoLabels([]))
    api.get<{ milestones: Milestone[] }>(`${base}/milestones`).then((data) => setRepoMilestones(data.milestones || [])).catch(() => setRepoMilestones([]))
  }, [base, canWrite])

  useEffect(() => {
    setSelectedMilestone(pr?.milestone?.id || '')
  }, [pr?.milestone?.id])

  if (loading) return <LoadingBlock />
  if (error) return <ErrorBanner message={error} />
  if (!pr) return <EmptyState title={t("Pull request not found")} />

  const canClose = Boolean(actor && pr.state === 'open' && (canWrite || actor.uri === pr.author))
  const canReopen = Boolean(actor && pr.state === 'closed' && (canWrite || actor.uri === pr.author))
  const canEditPR = Boolean(actor && pr.state === 'open' && (canWrite || actor.uri === pr.author))
  const canMarkReady = Boolean(actor && pr.state === 'open' && pr.draft && (canWrite || actor.uri === pr.author))

  async function addReview(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post<Review>(`${base}/pulls/${number}/reviews`, { state: reviewState, body: reviewBody })
      setReviewBody('')
      setMessage(t("Review submitted."))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function savePREdit(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.patch<PullRequest>(`${base}/pulls/${number}`, { title: editTitle, body: editBody, draft: editDraft })
      setEditingPR(false)
      setMessage(t("Pull request updated."))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function reopenPull() {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post<PullRequest>(`${base}/pulls/${number}/reopen`)
      setMessage(t("Pull request reopened."))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function dismissReview(reviewId: string) {
    if (!window.confirm(t("Dismiss this review?"))) return
    setBusy(true)
    setError(null)
    try {
      await api.post(`${base}/pulls/${number}/reviews/${encodeURIComponent(reviewId)}/dismiss`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function addPRLabel() {
    if (!selectedLabel) return
    setBusy(true)
    setError(null)
    try {
      await api.post(`${base}/pulls/${number}/labels`, { labelId: selectedLabel })
      setSelectedLabel('')
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function removePRLabel(labelId: string) {
    setBusy(true)
    setError(null)
    try {
      await api.delete(`${base}/pulls/${number}/labels/${encodeURIComponent(labelId)}`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function addPRAssignee(event: FormEvent) {
    event.preventDefault()
    if (!assignee.trim()) return
    setBusy(true)
    setError(null)
    try {
      await api.post(`${base}/pulls/${number}/assignees`, { username: assignee.trim() })
      setAssignee('')
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function removePRAssignee(username: string) {
    setBusy(true)
    setError(null)
    try {
      await api.delete(`${base}/pulls/${number}/assignees/${encodeURIComponent(username)}`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function updatePRMilestone() {
    setBusy(true)
    setError(null)
    try {
      await api.patch(`${base}/pulls/${number}/metadata`, { milestone: selectedMilestone || null })
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function savePRCommentEdit(event: FormEvent, commentId: string) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await api.patch(`${base}/pulls/${number}/comments/${encodeURIComponent(commentId)}`, { body: editCommentBody })
      setEditingCommentId(null)
      setEditCommentBody('')
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function closePull() {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post<PullRequest>(`${base}/pulls/${number}/close`)
      setMessage(t("Pull request closed."))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function mergePull() {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post<PullRequest>(`${base}/pulls/${number}/merge`, { method: mergeMethod })
      setMessage(t('Pull request merged ({method}).', { method: mergeMethod }))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function addComment(event: FormEvent) {
    event.preventDefault()
    setCommentBusy(true)
    setError(null)
    setMessage(null)
    try {
      const parsedLine = Number.parseInt(commentLine, 10)
      await api.post(`${base}/pulls/${number}/comments`, {
        body: commentBody,
        path: commentPath.trim(),
        line: commentLine.trim() && parsedLine > 0 ? parsedLine : null,
      })
      setCommentBody('')
      setCommentPath('')
      setCommentLine('')
      setMessage(t("Comment added."))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setCommentBusy(false)
    }
  }

  async function deletePRComment(commentId: string) {
    if (!window.confirm(t("Delete this comment?"))) return
    setError(null)
    try {
      await api.delete(`${base}/pulls/${number}/comments/${encodeURIComponent(commentId)}`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function toggleMergeQueue() {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      if (queued) {
        await api.delete(`${base}/pulls/${number}/merge-queue`)
        setMessage(t("Removed from merge queue."))
      } else {
        await api.post(`${base}/pulls/${number}/merge-queue`, { method: mergeMethod })
        setMessage(t("Added to merge queue."))
      }
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function toggleAutoMerge() {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post(`${base}/pulls/${number}/auto-merge`, { enabled: !pr?.autoMerge, method: mergeMethod })
      setMessage(pr?.autoMerge ? t('Auto-merge disabled.') : t('Auto-merge enabled.'))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function markReady() {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post<PullRequest>(`${base}/pulls/${number}/ready`)
      setMessage(t("Draft marked as ready for review."))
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
        title={
          <span>
            {pr.title} <span className="muted">#{pr.number}</span>
          </span>
        }
        subtitle={
          <span>
            <StateBadge state={pr.state} />{' '}
            {pr.draft ? <span className="badge badge-state-draft">{t("draft")}</span> : null}{' '}
            <code>{pr.sourceRef}</code> → <code>{pr.targetRef}</code> {t("· opened")}{' '}
            {formatDate(pr.createdAt)} {t("by")} <ActorLink uri={pr.author} />
          </span>
        }
        actions={
          <div className="button-row">
            {canMarkReady ? (
              <button type="button" className="btn" onClick={markReady} disabled={busy}>{t("Mark ready")} </button>
            ) : null}
            {canWrite && pr.state === 'open' ? (
              <>
                <button type="button" className={pr.autoMerge ? 'btn' : 'btn btn-small'} onClick={toggleAutoMerge} disabled={busy}>
                  {pr.autoMerge ? t("Disable auto-merge") : t("Auto-merge")}
                </button>
                <button type="button" className={queued ? 'btn' : 'btn btn-small'} onClick={toggleMergeQueue} disabled={busy}>
                  {queued ? t("Leave merge queue") : t("Add to merge queue")}
                </button>
                <select
                  value={mergeMethod}
                  onChange={(e) => setMergeMethod(e.target.value as 'merge' | 'squash' | 'rebase')}
                  aria-label={t("Merge method")}
                  className="merge-method-select"
                >
                  <option value="merge">{t("Merge commit")}</option>
                  <option value="squash">{t("Squash and merge")}</option>
                  <option value="rebase">{t("Rebase and merge")}</option>
                </select>
                <button type="button" className="btn btn-primary" onClick={mergePull} disabled={busy || pr.draft}>{t("Merge pull request")} </button>
              </>
            ) : null}
            {canEditPR ? (
              <button
                type="button"
                className="btn"
                onClick={() => {
                  setEditTitle(pr.title)
                  setEditBody(pr.body)
                  setEditDraft(pr.draft)
                  setEditingPR((v) => !v)
                }}
                disabled={busy}
              >{editingPR ? t("Cancel") : t("Edit pull request")} </button>
            ) : null}
            {canClose ? (
              <button type="button" className="btn btn-danger" onClick={closePull} disabled={busy}>{t("Close")} </button>
            ) : null}
            {canReopen ? (
              <button type="button" className="btn btn-primary" onClick={reopenPull} disabled={busy}>{t("Reopen")} </button>
            ) : null}
          </div>
        }
      />
      <ErrorBanner message={error} />
      <SuccessBanner message={message} />
      <div className="pr-layout">
        <div>
          <section className="card">
            {editingPR ? (
              <form className="form-stack" onSubmit={savePREdit}>
                <label>
                  <span>{t("Title")}</span>
                  <input value={editTitle} onChange={(e) => setEditTitle(e.target.value)} required maxLength={200} />
                </label>
                <label>
                  <span>{t("Description")}</span>
                  <textarea value={editBody} onChange={(e) => setEditBody(e.target.value)} rows={6} />
                </label>
                <label className="checkbox-row">
                  <input type="checkbox" checked={editDraft} onChange={(e) => setEditDraft(e.target.checked)} />
                  <span>{t("Draft")}</span>
                </label>
                <div className="form-actions">
                  <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? t("Saving…") : t("Save pull request")} </button>
                  <button type="button" className="btn" onClick={() => setEditingPR(false)}>{t("Cancel")} </button>
                </div>
              </form>
            ) : (
              <TextBlock text={pr.body} />
            )}
            <dl className="meta-list compact">
              <div>
                <dt>{t("Source")}</dt>
                <dd>
                  <span className="mono-wrap">{pr.sourceRepository}</span> · <code>{pr.sourceRef}</code>
                </dd>
              </div>
              <div>
                <dt>{t("Target")}</dt>
                <dd>
                  <code>{pr.targetRef}</code>
                </dd>
              </div>
              <div>
                <dt>{t("Base")}</dt>
                <dd>
                  <code>{shortSHA(pr.baseSha)}</code>
                </dd>
              </div>
              <div>
                <dt>{t("Head")}</dt>
                <dd>
                  <code>{shortSHA(pr.headSha)}</code>
                </dd>
              </div>
              {pr.state === 'merged' ? (
                <div>
                  <dt>{t("Merged")}</dt>
                  <dd>
                    <code>{shortSHA(pr.mergedSha || '')}</code> {t("by")} {pr.mergedBy ? <ActorLink uri={pr.mergedBy} /> : '—'}{' '}
                    {pr.mergedAt ? `· ${formatDate(pr.mergedAt)}` : ''}
                  </dd>
                </div>
              ) : null}
            </dl>
          </section>

          <section className="card">
            <h2>{t("Conversation (")}{pr.comments?.length || 0})</h2>
            {pr.comments && pr.comments.length > 0 ? (
              <div className="review-list">
                {pr.comments.map((comment) => (
                  <article key={comment.id} className="review-item">
                    <div className="review-head">
                      <ActorLink uri={comment.author} />
                      <span className="muted small">{timeAgo(comment.createdAt)}</span>
                      {comment.path ? (
                        <span className="badge">
                          {comment.path}
                          {comment.line ? `:${comment.line}` : ''}
                        </span>
                      ) : null}
                    </div>
                    {editingCommentId === comment.id ? (
                      <form className="form-stack" onSubmit={(event) => void savePRCommentEdit(event, comment.id)}>
                        <textarea value={editCommentBody} onChange={(e) => setEditCommentBody(e.target.value)} rows={3} required />
                        <div className="form-actions">
                          <button type="submit" className="btn btn-primary btn-small" disabled={busy}>{t("Save")} </button>
                          <button type="button" className="btn btn-small" onClick={() => setEditingCommentId(null)}>{t("Cancel")} </button>
                        </div>
                      </form>
                    ) : (
                      <TextBlock text={comment.body} />
                    )}
                    {actor && (actor.uri === comment.author || canWrite) ? (
                      <span className="button-row">
                        <button
                          type="button"
                          className="btn btn-small"
                          onClick={() => {
                            setEditingCommentId(comment.id)
                            setEditCommentBody(comment.body)
                          }}
                        >{t("Edit")} </button>
                        <button type="button" className="btn btn-small btn-danger" onClick={() => void deletePRComment(comment.id)}>{t("Delete")} </button>
                      </span>
                    ) : null}
                  </article>
                ))}
              </div>
            ) : (
              <p className="muted small">{t("No comments yet.")}</p>
            )}
            {actor && pr.state !== 'merged' ? (
              <form className="form-stack comment-form" onSubmit={addComment}>
                <label>
                  <span>{t("Comment")}</span>
                  <textarea
                    value={commentBody}
                    onChange={(e) => setCommentBody(e.target.value)}
                    rows={3}
                    placeholder={t("Write a comment…")}
                    required
                  />
                </label>
                <div className="form-grid">
                  <label>
                    <span>{t("File path (optional)")}</span>
                    <input value={commentPath} onChange={(e) => setCommentPath(e.target.value)} placeholder="src/main.go" />
                  </label>
                  <label>
                    <span>{t("Line (optional)")}</span>
                    <input type="number" min={1} value={commentLine} onChange={(e) => setCommentLine(e.target.value)} />
                  </label>
                </div>
                <div className="form-actions">
                  <button type="submit" className="btn btn-primary" disabled={commentBusy}>
                    {commentBusy ? t("Posting…") : t("Post comment")}
                  </button>
                </div>
              </form>
            ) : null}
          </section>

          <section className="card">
            <h2>{t("Commits (")}{pr.commits.length})</h2>
            {pr.commits.length === 0 ? (
              <p className="muted">{t("No commits recorded.")}</p>
            ) : (
              <ul className="commit-list">
                {pr.commits.map((commit) => (
                  <li key={commit.sha}>
                    <code>{shortSHA(commit.sha)}</code> <span>{commit.message}</span>
                    <span className="muted small"> · {commit.authorName}</span>
                  </li>
                ))}
              </ul>
            )}
          </section>

          <section className="card">
            <h2>{t("Changes")}</h2>
            {diff && diff.files.length > 0 ? (
              <ul className="file-list">
                {diff.files.map((file: FileDiff) => {
                  const fileComments = (pr.comments || []).filter((comment) => comment.path === file.path)
                  return (
                    <li key={file.path}>
                      <div className="file-list-row">
                        <span>{file.path}</span>
                        <span className="diff-stat">
                          <span className="plus">+{file.added}</span> <span className="minus">-{file.deleted}</span>
                        </span>
                        {actor ? (
                          <button
                            type="button"
                            className="btn btn-small"
                            onClick={() => {
                              setCommentPath(file.path)
                              setCommentLine('')
                              setMessage(t('Commenting on {path} — fill in the conversation form below.', { path: file.path }))
                            }}
                          >{t("Comment")} </button>
                        ) : null}
                      </div>
                      {fileComments.length > 0 ? (
                        <div className="inline-comments">
                          {fileComments.map((comment) => (
                            <div key={comment.id} className="inline-comment">
                              <div className="review-head">
                                <ActorLink uri={comment.author} />
                                {comment.line ? <span className="badge">{t("line")} {comment.line}</span> : null}
                                <span className="muted small">{timeAgo(comment.createdAt)}</span>
                              </div>
                              <TextBlock text={comment.body} />
                            </div>
                          ))}
                        </div>
                      ) : null}
                    </li>
                  )
                })}
              </ul>
            ) : null}
            <PatchView patch={diff?.patch || ''} />
          </section>
        </div>

        <aside>
          <section className="card">
            <h3>{t("Milestone")}</h3>
            {pr.milestone ? (
              <div className="milestone-current">
                <strong>{pr.milestone.title}</strong> <span className="muted small">#{pr.milestone.number}</span>
              </div>
            ) : (
              <span className="muted small">{t("No milestone")}</span>
            )}
            {canWrite ? (
              <div className="inline-form">
                <select value={selectedMilestone} onChange={(e) => setSelectedMilestone(e.target.value)} aria-label={t("Select milestone")}>
                  <option value="">{t("No milestone")}</option>
                  {repoMilestones.map((milestone) => (
                    <option key={milestone.id} value={milestone.id}>#{milestone.number} {milestone.title}</option>
                  ))}
                </select>
                <button type="button" className="btn btn-small" onClick={updatePRMilestone} disabled={busy}>{t("Set")} </button>
              </div>
            ) : null}
          </section>
          <section className="card">
            <h3>{t("Labels")}</h3>
            <div className="issue-labels">
              {(pr.labels || []).length === 0 ? <span className="muted small">{t("None")}</span> : null}
              {(pr.labels || []).map((label) => (
                <span key={label.id} className="label-chip" style={{ borderColor: `#${label.color}` }}>
                  {label.name}
                  {canWrite ? (
                    <button type="button" className="chip-remove" aria-label={`Remove ${label.name}`} onClick={() => void removePRLabel(label.id)}>×</button>
                  ) : null}
                </span>
              ))}
            </div>
            {canWrite ? (
              <div className="inline-form">
                <select value={selectedLabel} onChange={(e) => setSelectedLabel(e.target.value)} aria-label={t("Select label")}>
                  <option value="">{t("Add label…")}</option>
                  {repoLabels.filter((label) => !(pr.labels || []).some((l) => l.id === label.id)).map((label) => (
                    <option key={label.id} value={label.id}>{label.name}</option>
                  ))}
                </select>
                <button type="button" className="btn btn-small" onClick={addPRLabel} disabled={!selectedLabel || busy}>{t("Add")} </button>
              </div>
            ) : null}
          </section>
          <section className="card">
            <h3>{t("Assignees")}</h3>
            <div className="assignee-list">
              {(pr.assignees || []).length === 0 ? <span className="muted small">{t("Unassigned")}</span> : null}
              {(pr.assignees || []).map((uri) => (
                <span key={uri} className="assignee-chip">
                  <ActorLink uri={uri} />
                  {canWrite ? (
                    <button type="button" className="chip-remove" aria-label={t("Remove assignee")} onClick={() => void removePRAssignee(uri.split('/').pop() || '')}>×</button>
                  ) : null}
                </span>
              ))}
            </div>
            {canWrite ? (
              <form className="inline-form" onSubmit={addPRAssignee}>
                <input value={assignee} onChange={(e) => setAssignee(e.target.value)} placeholder="username" />
                <button type="submit" className="btn btn-small" disabled={busy}>{t("Assign")} </button>
              </form>
            ) : null}
          </section>
          {pr.checks && pr.checks.length > 0 ? (
            <section className="card">
              <h3>{t("Checks (")}{pr.checks.length})</h3>
              {pr.checksState ? <p className="muted small">{t("Combined status:")} {pr.checksState}</p> : null}
              <ul className="check-list">
                {pr.checks.map((check) => (
                  <li key={check.context}>
                    <StateBadge state={check.state} />
                    <div>
                      <strong>{check.context}</strong>
                      {check.description ? <div className="muted small">{check.description}</div> : null}
                      {check.targetUrl ? (
                        <a href={check.targetUrl} target="_blank" rel="noreferrer" className="small">{t("Details")} </a>
                      ) : null}
                    </div>
                  </li>
                ))}
              </ul>
            </section>
          ) : null}
          <section className="card">
            <h3>{t("Reviews (")}{pr.reviews.length})</h3>
            {pr.reviews.length === 0 ? (
              <p className="muted small">{t("No reviews yet.")}</p>
            ) : (
              <div className="review-list">
                {pr.reviews.map((review) => (
                  <article key={review.id} className="review-item">
                    <div className="review-head">
                      <StateBadge state={review.state} />
                      <ActorLink uri={review.reviewer} />
                    </div>
                    {review.body ? <TextBlock text={review.body} /> : null}
                    <span className="muted small">{t("on")} <code>{shortSHA(review.commitSha)}</code> · {timeAgo(review.createdAt)}
                      {review.dismissedAt ? ` · ${t("dismissed")}` : ''}
                    </span>
                    {actor && !review.dismissedAt && (actor.uri === review.reviewer || canWrite) ? (
                      <button type="button" className="btn btn-small" onClick={() => void dismissReview(review.id)} disabled={busy}>{t("Dismiss")} </button>
                    ) : null}
                  </article>
                ))}
              </div>
            )}
          </section>
          {actor && pr.state === 'open' ? (
            <form className="card form-card" onSubmit={addReview}>
              <h3>{t("Submit a review")}</h3>
              <label>
                <span>{t("Review state")}</span>
                <select value={reviewState} onChange={(e) => setReviewState(e.target.value as typeof reviewState)}>
                  <option value="commented">{t("Comment")}</option>
                  <option value="approved">{t("Approve")}</option>
                  <option value="changes_requested">{t("Request changes")}</option>
                </select>
              </label>
              <label>
                <span>{t("Comment")}</span>
                <textarea value={reviewBody} onChange={(e) => setReviewBody(e.target.value)} rows={3} />
              </label>
              <button type="submit" className="btn btn-primary" disabled={busy}>
                {busy ? t("Submitting…") : t("Submit review")}
              </button>
            </form>
          ) : null}
        </aside>
      </div>
    </div>
  )
}

function ReleaseAssetList({ base, release, canWrite, onChanged }: { base: string; release: Release; canWrite: boolean; onChanged: () => Promise<void> }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const assets: ReleaseAsset[] = release.assets || []

  function formatSize(size: number): string {
    if (size < 1024) return `${size} B`
    if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`
    return `${(size / (1024 * 1024)).toFixed(1)} MB`
  }

  async function upload(event: FormEvent) {
    event.preventDefault()
    const form = event.currentTarget as HTMLFormElement
    const input = form.elements.namedItem('asset') as HTMLInputElement | null
    const file = input?.files?.[0]
    if (!file) return
    setBusy(true)
    setError(null)
    try {
      const data = new FormData()
      data.append('file', file)
      await api.upload(`${base}/releases/${encodeURIComponent(release.id)}/assets`, data)
      form.reset()
      await onChanged()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function remove(assetId: string) {
    if (!window.confirm(t("Delete this asset?"))) return
    setBusy(true)
    setError(null)
    try {
      await api.delete(`${base}/releases/${encodeURIComponent(release.id)}/assets/${encodeURIComponent(assetId)}`)
      await onChanged()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="release-assets">
      <ErrorBanner message={error} />
      {assets.length > 0 ? (
        <ul className="asset-list">
          {assets.map((asset) => (
            <li key={asset.id}>
              <a href={`${base}/releases/${encodeURIComponent(release.id)}/assets/${encodeURIComponent(asset.id)}`}>
                {asset.name}
              </a>
              <span className="muted small"> · {formatSize(asset.size)} · {asset.downloadCount} {t("downloads")}</span>
              {canWrite ? (
                <button type="button" className="btn btn-small btn-danger" disabled={busy} onClick={() => void remove(asset.id)}>{t("Remove")} </button>
              ) : null}
            </li>
          ))}
        </ul>
      ) : null}
      {canWrite ? (
        <form className="inline-form" onSubmit={upload}>
          <input type="file" name="asset" required aria-label={t("Release asset file")} />
          <button type="submit" className="btn btn-small" disabled={busy}>
            {busy ? t("Uploading…") : t("Upload asset")}
          </button>
        </form>
      ) : null}
    </div>
  )
}

export function ReleasesPage() {
  const { repo, canWrite } = useRepo()
  const base = repoApi(repo.owner.username, repo.name)
  const [releases, setReleases] = useState<Release[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [showDrafts, setShowDrafts] = useState(false)
  const [showForm, setShowForm] = useState(false)
  const [tagName, setTagName] = useState('')
  const [name, setName] = useState('')
  const [body, setBody] = useState('')
  const [prerelease, setPrerelease] = useState(false)
  const [draft, setDraft] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [editingReleaseId, setEditingReleaseId] = useState<string | null>(null)
  const [editName, setEditName] = useState('')
  const [editBody, setEditBody] = useState('')
  const [editPrerelease, setEditPrerelease] = useState(false)
  const [editDraft, setEditDraft] = useState(false)

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const suffix = canWrite && showDrafts ? '?includeDrafts=1' : ''
      const data = await api.get<{ releases: Release[] }>(`${base}/releases${suffix}`)
      setReleases(data.releases || [])
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [base, canWrite, showDrafts])

  useEffect(() => {
    void load()
  }, [load])

  async function createRelease(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setFormError(null)
    try {
      await api.post(`${base}/releases`, { tagName, name, body, draft, prerelease })
      setTagName('')
      setName('')
      setBody('')
      setDraft(false)
      setPrerelease(false)
      setShowForm(false)
      await load()
    } catch (err) {
      setFormError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function publishRelease(release: Release) {
    setError(null)
    try {
      await api.patch(`${base}/releases/${encodeURIComponent(release.id)}`, { draft: false })
      await load()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function saveReleaseEdit(event: FormEvent, release: Release) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await api.patch(`${base}/releases/${encodeURIComponent(release.id)}`, {
        name: editName,
        body: editBody,
        prerelease: editPrerelease,
        draft: editDraft,
      })
      setEditingReleaseId(null)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function deleteRelease(release: Release) {
    if (!window.confirm(t('Delete release {tag}?', { tag: release.tagName }))) return
    setError(null)
    try {
      await api.delete(`${base}/releases/${encodeURIComponent(release.id)}`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  return (
    <div>
      <PageHeader
        title={t("Releases")}
        subtitle={t('Published releases for {repo}', { repo: `${repo.owner.username}/${repo.name}` })}
        actions={
          canWrite ? (
            <div className="button-row">
              <label className="inline-check">
                <input type="checkbox" checked={showDrafts} onChange={(e) => setShowDrafts(e.target.checked)} />
                <span>{t("Show drafts")}</span>
              </label>
              <button type="button" className="btn btn-primary" onClick={() => setShowForm((v) => !v)}>
                {showForm ? t("Close") : t("New release")}
              </button>
            </div>
          ) : null
        }
      />

      {showForm && canWrite ? (
        <form className="card form-card" onSubmit={createRelease}>
          <h2>{t("Create a release")}</h2>
          <p className="muted">{t("Push a tag first, then attach release notes to it (for example")} <code>git tag v1.0.0 && git push origin v1.0.0</code>).
          </p>
          <ErrorBanner message={formError} />
          <div className="form-grid">
            <label>
              <span>{t("Tag")}</span>
              <input value={tagName} onChange={(e) => setTagName(e.target.value)} placeholder="v1.0.0" required />
            </label>
            <label>
              <span>{t("Release name")}</span>
              <input value={name} onChange={(e) => setName(e.target.value)} placeholder={t("Version 1.0.0")} />
            </label>
          </div>
          <label>
            <span>{t("Release notes")}</span>
            <textarea value={body} onChange={(e) => setBody(e.target.value)} rows={5} />
          </label>
          <div className="button-row">
            <label className="inline-check">
              <input type="checkbox" checked={prerelease} onChange={(e) => setPrerelease(e.target.checked)} />
              <span>{t("Pre-release")}</span>
            </label>
            <label className="inline-check">
              <input type="checkbox" checked={draft} onChange={(e) => setDraft(e.target.checked)} />
              <span>{t("Draft")}</span>
            </label>
          </div>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={busy}>
              {busy ? t("Creating…") : t("Create release")}
            </button>
            <button type="button" className="btn" onClick={() => setShowForm(false)}>{t("Cancel")} </button>
          </div>
        </form>
      ) : null}

      <ErrorBanner message={error} />
      {loading ? (
        <LoadingBlock />
      ) : releases.length === 0 ? (
        <EmptyState title={t("No releases yet")}>
          <p className="muted">{t("Tag a commit and create a release to publish notes for it.")}</p>
        </EmptyState>
      ) : (
        <div className="release-list">
          {releases.map((release) => (
            <article key={release.id} className="card release-card">
              <div className="release-head">
                <div>
                  <span className="badge">{release.tagName}</span>
                  <h2>{release.name || release.tagName}</h2>
                  <p className="muted small">
                    <ActorLink uri={release.author} /> · {release.draft ? t("draft") : `published ${formatDate(release.publishedAt || release.createdAt)}`}
                    {release.prerelease ? ' · pre-release' : ''}
                  </p>
                </div>
                {canWrite ? (
                  <div className="button-row">
                    {release.draft ? (
                      <button type="button" className="btn btn-small btn-primary" onClick={() => void publishRelease(release)}>{t("Publish")} </button>
                    ) : null}
                    <button
                      type="button"
                      className="btn btn-small"
                      onClick={() => {
                        setEditingReleaseId(release.id)
                        setEditName(release.name)
                        setEditBody(release.body)
                        setEditPrerelease(release.prerelease)
                        setEditDraft(release.draft)
                      }}
                    >{t("Edit")} </button>
                    <button type="button" className="btn btn-small btn-danger" onClick={() => void deleteRelease(release)}>{t("Delete")} </button>
                  </div>
                ) : null}
              </div>
              {editingReleaseId === release.id ? (
                <form className="form-stack" onSubmit={(event) => void saveReleaseEdit(event, release)}>
                  <label>
                    <span>{t("Release name")}</span>
                    <input value={editName} onChange={(e) => setEditName(e.target.value)} />
                  </label>
                  <label>
                    <span>{t("Release notes")}</span>
                    <textarea value={editBody} onChange={(e) => setEditBody(e.target.value)} rows={5} />
                  </label>
                  <div className="button-row">
                    <label className="inline-check">
                      <input type="checkbox" checked={editPrerelease} onChange={(e) => setEditPrerelease(e.target.checked)} />
                      <span>{t("Pre-release")}</span>
                    </label>
                    <label className="inline-check">
                      <input type="checkbox" checked={editDraft} onChange={(e) => setEditDraft(e.target.checked)} />
                      <span>{t("Draft")}</span>
                    </label>
                  </div>
                  <div className="form-actions">
                    <button type="submit" className="btn btn-primary btn-small" disabled={busy}>{t("Save")} </button>
                    <button type="button" className="btn btn-small" onClick={() => setEditingReleaseId(null)}>{t("Cancel")} </button>
                  </div>
                </form>
              ) : release.body ? (
                <TextBlock text={release.body} />
              ) : (
                <p className="muted">{t("No release notes.")}</p>
              )}
              <ReleaseAssetList base={base} release={release} canWrite={canWrite} onChanged={load} />
            </article>
          ))}
        </div>
      )}
    </div>
  )
}

function WebhooksSettings({ base }: { base: string }) {
  const [webhooks, setWebhooks] = useState<Webhook[]>([])
  const [url, setUrl] = useState('')
  const [eventIssues, setEventIssues] = useState(true)
  const [eventPulls, setEventPulls] = useState(true)
  const [eventReleases, setEventReleases] = useState(true)
  const [eventPush, setEventPush] = useState(true)
  const [secret, setSecret] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [selected, setSelected] = useState<string | null>(null)
  const [deliveries, setDeliveries] = useState<WebhookDelivery[]>([])

  const load = useCallback(async () => {
    try {
      const data = await api.get<{ webhooks: Webhook[] }>(`${base}/webhooks`)
      setWebhooks(data.webhooks || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }, [base])

  useEffect(() => {
    void load()
  }, [load])

  async function loadDeliveries(webhookId: string) {
    setSelected(webhookId)
    try {
      const data = await api.get<{ deliveries: WebhookDelivery[] }>(
        `${base}/webhooks/${encodeURIComponent(webhookId)}/deliveries?limit=25`,
      )
      setDeliveries(data.deliveries || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function createWebhook(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setMessage(null)
    setSecret(null)
    const events: string[] = []
    if (eventIssues) events.push('issues')
    if (eventPulls) events.push('pull_requests')
    if (eventReleases) events.push('releases')
    if (eventPush) events.push('push')
    try {
      const created = await api.post<Webhook>(`${base}/webhooks`, { url, events })
      setUrl('')
      setSecret(created.secret || '')
      setMessage(t('Webhook created for {url}. Copy the signing secret now; it will not be shown again.', { url: created.url }))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function toggleWebhook(webhook: Webhook) {
    setError(null)
    try {
      await api.patch(`${base}/webhooks/${encodeURIComponent(webhook.id)}`, { active: !webhook.active })
      await load()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function rotateSecret(webhook: Webhook) {
    setError(null)
    setMessage(null)
    try {
      const updated = await api.patch<Webhook>(`${base}/webhooks/${encodeURIComponent(webhook.id)}`, {
        rotateSecret: true,
      })
      setSecret(updated.secret || '')
      setMessage(t("Signing secret rotated. Update your endpoint now."))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function deleteWebhook(webhook: Webhook) {
    if (!window.confirm(t('Delete webhook {url}?', { url: webhook.url }))) return
    setError(null)
    try {
      await api.delete(`${base}/webhooks/${encodeURIComponent(webhook.id)}`)
      if (selected === webhook.id) {
        setSelected(null)
        setDeliveries([])
      }
      await load()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function pingWebhook(webhook: Webhook) {
    setError(null)
    try {
      await api.post(`${base}/webhooks/${encodeURIComponent(webhook.id)}/ping`)
      setMessage(t("Test ping queued."))
      await loadDeliveries(webhook.id)
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function retryDelivery(webhookId: string, deliveryId: string) {
    setError(null)
    try {
      await api.post(
        `${base}/webhooks/${encodeURIComponent(webhookId)}/deliveries/${encodeURIComponent(deliveryId)}/retry`,
      )
      await loadDeliveries(webhookId)
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  return (
    <section className="card form-card">
      <h2>{t("Webhooks")}</h2>
      <p className="muted">{t("Send signed JSON deliveries to external endpoints when issues, pull requests, or releases change. Each request includes")} <code>X-Nexora-Event</code>, <code>X-Nexora-Delivery</code>{t(", and")} <code>X-Nexora-Signature</code>{' '}
        (<code>sha256=HMAC(secret, body)</code>).
      </p>
      <ErrorBanner message={error} />
      <SuccessBanner message={message} />
      {secret ? (
        <div className="banner banner-success token-reveal">
          <div>
            <strong>{t("Signing secret")}</strong>
            <code>{secret}</code>
          </div>
          <CopyButton value={secret} />
        </div>
      ) : null}
      <form className="form-stack" onSubmit={createWebhook}>
        <div className="form-grid">
          <label>
            <span>{t("Payload URL")}</span>
            <input
              value={url}
              onChange={(e) => setUrl(e.target.value)}
              placeholder="https://ci.example/hooks/nexora"
              type="url"
              required
            />
          </label>
          <div>
            <span className="field-label">{t("Events")}</span>
            <div className="button-row">
              <label className="inline-check">
                <input type="checkbox" checked={eventIssues} onChange={(e) => setEventIssues(e.target.checked)} />
                <span>{t("Issues")}</span>
              </label>
              <label className="inline-check">
                <input type="checkbox" checked={eventPulls} onChange={(e) => setEventPulls(e.target.checked)} />
                <span>{t("Pull requests")}</span>
              </label>
              <label className="inline-check">
                <input type="checkbox" checked={eventReleases} onChange={(e) => setEventReleases(e.target.checked)} />
                <span>{t("Releases")}</span>
              </label>
              <label className="inline-check">
                <input type="checkbox" checked={eventPush} onChange={(e) => setEventPush(e.target.checked)} />
                <span>{t("Push")}</span>
              </label>
            </div>
          </div>
        </div>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? t("Creating…") : t("Add webhook")}
          </button>
        </div>
      </form>

      {webhooks.length === 0 ? (
        <p className="muted">{t("No webhooks configured.")}</p>
      ) : (
        <div className="table-wrap">
          <table className="data-table">
            <thead>
              <tr>
                <th>{t("URL")}</th>
                <th>{t("Events")}</th>
                <th>{t("Status")}</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {webhooks.map((webhook) => (
                <tr key={webhook.id}>
                  <td className="mono-wrap">{webhook.url}</td>
                  <td>{webhook.events.join(', ')}</td>
                  <td>{webhook.active ? t('active') : t('disabled')}</td>
                  <td>
                    <div className="button-row">
                      <button type="button" className="btn btn-small" onClick={() => void loadDeliveries(webhook.id)}>{t("Deliveries")} </button>
                      <button type="button" className="btn btn-small" onClick={() => void pingWebhook(webhook)}>{t("Ping")} </button>
                      <button type="button" className="btn btn-small" onClick={() => void toggleWebhook(webhook)}>
                        {webhook.active ? t("Disable") : t("Enable")}
                      </button>
                      <button type="button" className="btn btn-small" onClick={() => void rotateSecret(webhook)}>{t("Rotate secret")} </button>
                      <button type="button" className="btn btn-small btn-danger" onClick={() => void deleteWebhook(webhook)}>{t("Delete")} </button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {selected ? (
        <div>
          <h3>{t("Recent deliveries")}</h3>
          {deliveries.length === 0 ? (
            <p className="muted">{t("No deliveries yet.")}</p>
          ) : (
            <div className="table-wrap">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>{t("Event")}</th>
                    <th>{t("Status")}</th>
                    <th>{t("Attempts")}</th>
                    <th>{t("Response")}</th>
                    <th>{t("Created")}</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {deliveries.map((delivery) => (
                    <tr key={delivery.id}>
                      <td>
                        <code>{delivery.event}</code>
                      </td>
                      <td>{t(delivery.status)}</td>
                      <td>{delivery.attempts}</td>
                      <td className="mono-wrap">
                        {delivery.lastStatusCode ? `${delivery.lastStatusCode}` : '—'}
                        {delivery.lastError ? ` ${delivery.lastError}` : ''}
                      </td>
                      <td>{timeAgo(delivery.createdAt)}</td>
                      <td>
                        {delivery.status === 'failed' || delivery.status === 'dead' || delivery.status === 'delivered' ? (
                          <button
                            type="button"
                            className="btn btn-small"
                            onClick={() => void retryDelivery(selected, delivery.id)}
                          >{t("Retry")} </button>
                        ) : null}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      ) : null}
    </section>
  )
}

function DeployKeysSettings({ base }: { base: string }) {
  const [keys, setKeys] = useState<Array<{ id: string; name: string; fingerprint: string; readOnly: boolean; createdAt: string; lastUsedAt?: string }>>([])
  const [name, setName] = useState('')
  const [publicKey, setPublicKey] = useState('')
  const [readOnly, setReadOnly] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const load = useCallback(async () => {
    try {
      const data = await api.get<{ keys: Array<{ id: string; name: string; fingerprint: string; readOnly: boolean; createdAt: string; lastUsedAt?: string }> }>(`${base}/deploy-keys`)
      setKeys(data.keys || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }, [base])

  useEffect(() => {
    void load()
  }, [load])

  async function addKey(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.post(`${base}/deploy-keys`, { name, publicKey, readOnly })
      setName('')
      setPublicKey('')
      setReadOnly(true)
      setMessage(t("Deploy key added."))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function removeKey(id: string) {
    if (!window.confirm(t("Delete this deploy key?"))) return
    setError(null)
    try {
      await api.delete(`${base}/deploy-keys/${encodeURIComponent(id)}`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  return (
    <section className="card form-card">
      <h2>{t("Deploy keys")}</h2>
      <p className="muted">{t("Repository-scoped SSH keys for CI or automation. Read-only keys can clone/fetch but cannot push.")}</p>
      <ErrorBanner message={error} />
      <SuccessBanner message={message} />
      <form className="form-stack" onSubmit={addKey}>
        <div className="form-grid">
          <label>
            <span>{t("Name")}</span>
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder="ci-runner" maxLength={100} required />
          </label>
          <label>
            <span>{t("Public key")}</span>
            <textarea value={publicKey} onChange={(e) => setPublicKey(e.target.value)} rows={2} placeholder="ssh-ed25519 AAAA..." required />
          </label>
        </div>
        <label className="inline-check">
          <input type="checkbox" checked={readOnly} onChange={(e) => setReadOnly(e.target.checked)} />
          <span>{t("Read-only (no push)")}</span>
        </label>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? t("Adding…") : t("Add deploy key")}</button>
        </div>
      </form>
      {keys.length === 0 ? (
        <p className="muted">{t("No deploy keys yet.")}</p>
      ) : (
        <div className="table-wrap">
          <table className="data-table">
            <thead><tr><th>{t("Name")}</th><th>{t("Fingerprint")}</th><th>{t("Access")}</th><th>{t("Last used")}</th><th /></tr></thead>
            <tbody>
              {keys.map((key) => (
                <tr key={key.id}>
                  <td>{key.name}</td>
                  <td className="mono-wrap">{key.fingerprint}</td>
                  <td>{key.readOnly ? t('read-only') : t('read/write')}</td>
                  <td>{key.lastUsedAt ? timeAgo(key.lastUsedAt) : 'never'}</td>
                  <td><button type="button" className="btn btn-small btn-danger" onClick={() => void removeKey(key.id)}>{t("Remove")}</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}

export function RepoSettingsPage() {
  const { repo, reloadRepo, canAdmin } = useRepo()
  const base = repoApi(repo.owner.username, repo.name)
  const [description, setDescription] = useState(repo.description)
  const [homepageUrl, setHomepageUrl] = useState(repo.homepageUrl || '')
  const [visibility, setVisibility] = useState<'public' | 'private'>(repo.visibility)
  const [defaultBranch, setDefaultBranch] = useState(repo.defaultBranch)
  const [acceptRemote, setAcceptRemote] = useState(repo.acceptRemoteContributions)
  const [topics, setTopics] = useState((repo.topics || []).join(', '))
  const [archived, setArchived] = useState(Boolean(repo.archived))
  const [message, setMessage] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [members, setMembers] = useState<Member[]>([])
  const [memberUsername, setMemberUsername] = useState('')
  const [memberRole, setMemberRole] = useState('write')
  const [grants, setGrants] = useState<
    Array<{ id: string; actor: string; role: string; createdAt: string; revokedAt?: string }>
  >([])
  const [grantActor, setGrantActor] = useState('')
  const [grantRole, setGrantRole] = useState('read')
  const [templates, setTemplates] = useState<IssueTemplate[]>([])
  const [templateName, setTemplateName] = useState('')
  const [templateTitle, setTemplateTitle] = useState('')
  const [templateBody, setTemplateBody] = useState('')
  const [milestones, setMilestones] = useState<Milestone[]>([])
  const [milestoneTitle, setMilestoneTitle] = useState('')
  const [milestoneDescription, setMilestoneDescription] = useState('')
  const [milestoneDue, setMilestoneDue] = useState('')
  const [protections, setProtections] = useState<
    Array<{ pattern: string; requiredApprovals: number; requiredChecks: string[]; requiredReviewers?: string[]; createdAt: string; updatedAt: string }>
  >([])
  const [protectionPattern, setProtectionPattern] = useState('main')
  const [protectionApprovals, setProtectionApprovals] = useState('1')
  const [protectionChecks, setProtectionChecks] = useState('')
  const [protectionReviewers, setProtectionReviewers] = useState('')
  const [tagProtections, setTagProtections] = useState<Array<{ pattern: string; createdAt: string }>>([])
  const [tagPattern, setTagPattern] = useState('')
  const [labels, setLabels] = useState<Label[]>([])
  const [labelName, setLabelName] = useState('')
  const [labelColor, setLabelColor] = useState('6366f1')
  const [labelDescription, setLabelDescription] = useState('')
  const [editingLabelId, setEditingLabelId] = useState<string | null>(null)
  const [editingTemplateId, setEditingTemplateId] = useState<string | null>(null)
  const [editingMilestoneNumber, setEditingMilestoneNumber] = useState<number | null>(null)
  const [repoName, setRepoName] = useState(repo.name)
  const [repoOwner, setRepoOwner] = useState(repo.owner.username)
  const [lfsLocks, setLfsLocks] = useState<Array<{ id: string; path: string; owner: { name: string }; locked_at: string }>>([])
  const [lfsLockPath, setLfsLockPath] = useState('')

  const loadMembers = useCallback(async () => {
    if (!canAdmin) return
    try {
      const data = await api.get<{ members: Member[] }>(`${base}/members`)
      setMembers(data.members || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }, [base, canAdmin])

  const loadGrants = useCallback(async () => {
    if (!canAdmin || repo.visibility !== 'private') {
      setGrants([])
      return
    }
    try {
      const data = await api.get<{ grants: Array<{ id: string; actor: string; role: string; createdAt: string; revokedAt?: string }> }>(
        `${base}/grants`,
      )
      setGrants(data.grants || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }, [base, canAdmin, repo.visibility])

  useEffect(() => {
    void loadMembers()
  }, [loadMembers])

  useEffect(() => {
    void loadGrants()
  }, [loadGrants])

  const loadLabels = useCallback(async () => {
    if (!canAdmin) return
    try {
      const data = await api.get<{ labels: Label[] }>(`${base}/labels`)
      setLabels(data.labels || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }, [base, canAdmin])

  useEffect(() => {
    void loadLabels()
  }, [loadLabels])

  const loadIssueExtras = useCallback(async () => {
    if (!canAdmin) return
    try {
      const [templateData, milestoneData, protectionData, tagData] = await Promise.all([
        api.get<{ templates: IssueTemplate[] }>(`${base}/issue-templates`),
        api.get<{ milestones: Milestone[] }>(`${base}/milestones`),
        api.get<{ protections: Array<{ pattern: string; requiredApprovals: number; requiredChecks: string[]; requiredReviewers?: string[]; createdAt: string; updatedAt: string }> }>(
          `${base}/branch-protections`,
        ),
        api.get<{ protections: Array<{ pattern: string; createdAt: string }> }>(`${base}/tag-protections`),
      ])
      setTemplates(templateData.templates || [])
      setMilestones(milestoneData.milestones || [])
      setProtections(protectionData.protections || [])
      setTagProtections(tagData.protections || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }, [base, canAdmin])

  useEffect(() => {
    void loadIssueExtras()
  }, [loadIssueExtras])

  useEffect(() => {
    setDescription(repo.description)
    setHomepageUrl(repo.homepageUrl || '')
    setVisibility(repo.visibility)
    setDefaultBranch(repo.defaultBranch)
    setAcceptRemote(repo.acceptRemoteContributions)
    setTopics((repo.topics || []).join(', '))
    setArchived(Boolean(repo.archived))
    setRepoName(repo.name)
    setRepoOwner(repo.owner.username)
  }, [repo])

  const loadLFSLocks = useCallback(async () => {
    if (!canAdmin) return
    try {
      const data = await api.get<{ locks: Array<{ id: string; path: string; owner: { name: string }; locked_at: string }> }>(`${base}/lfs-locks`)
      setLfsLocks(data.locks || [])
    } catch {
      setLfsLocks([])
    }
  }, [base, canAdmin])

  useEffect(() => {
    void loadLFSLocks()
  }, [loadLFSLocks])

  if (!canAdmin) {
    return (
      <EmptyState title={t("Administrator access required")}>
        <p className="muted">{t("Only local repository owners and admins can change these settings.")}</p>
      </EmptyState>
    )
  }

  async function saveSettings(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      const updated = await api.patch<Repository>(base, {
        description,
        homepageUrl,
        visibility,
        defaultBranch,
        acceptRemoteContributions: acceptRemote,
        archived,
        name: repoName,
        owner: repoOwner,
        topics: topics
          .split(',')
          .map((topic) => topic.trim())
          .filter(Boolean),
      })
      await reloadRepo()
      if (updated.owner.username !== repo.owner.username || updated.name !== repo.name) {
        window.location.href = `/${updated.owner.username}/${updated.name}/settings`
        return
      }
      setMessage(t("Repository settings saved."))
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function deleteRepository() {
    if (!window.confirm(t('Delete repository {repo}? This cannot be undone.', { repo: `${repo.owner.username}/${repo.name}` }))) return
    setBusy(true)
    setError(null)
    try {
      await api.delete(base)
      window.location.href = '/'
    } catch (err) {
      setError(errorMessage(err))
      setBusy(false)
    }
  }

  async function createLFSLock(event: FormEvent) {
    event.preventDefault()
    setError(null)
    try {
      await api.post(`${base}/lfs-locks`, { path: lfsLockPath })
      setLfsLockPath('')
      await loadLFSLocks()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function unlockLFSLock(id: string) {
    setError(null)
    try {
      await api.delete(`${base}/lfs-locks/${encodeURIComponent(id)}`)
      await loadLFSLocks()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function addMember(event: FormEvent) {
    event.preventDefault()
    setError(null)
    try {
      await api.post(`${base}/members`, { username: memberUsername, role: memberRole })
      setMemberUsername('')
      await loadMembers()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function removeMember(username: string) {
    setError(null)
    try {
      await api.delete(`${base}/members/${encodeURIComponent(username)}`)
      await loadMembers()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function addGrant(event: FormEvent) {
    event.preventDefault()
    setError(null)
    setMessage(null)
    try {
      await api.post(`${base}/grants`, { actor: grantActor.trim(), role: grantRole })
      setGrantActor('')
      setMessage(t("Remote grant recorded and queued for delivery."))
      await loadGrants()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function saveProtection(event: FormEvent) {
    event.preventDefault()
    setError(null)
    setMessage(null)
    try {
      await api.put(`${base}/branch-protections`, {
        pattern: protectionPattern.trim(),
        requiredApprovals: Number.parseInt(protectionApprovals, 10) || 0,
        requiredChecks: protectionChecks
          .split(',')
          .map((check) => check.trim())
          .filter(Boolean),
        requiredReviewers: protectionReviewers
          .split(',')
          .map((reviewer) => reviewer.trim())
          .filter(Boolean),
      })
      setMessage(t("Branch protection saved."))
      await loadIssueExtras()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function saveTagProtection(event: FormEvent) {
    event.preventDefault()
    setError(null)
    setMessage(null)
    try {
      await api.put(`${base}/tag-protections`, { pattern: tagPattern.trim() })
      setTagPattern('')
      setMessage(t("Tag protection saved."))
      await loadIssueExtras()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function deleteTagProtection(pattern: string) {
    setError(null)
    setMessage(null)
    try {
      await api.delete(`${base}/tag-protections?pattern=${encodeURIComponent(pattern)}`)
      await loadIssueExtras()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function deleteProtection(pattern: string) {
    setError(null)
    setMessage(null)
    try {
      await api.delete(`${base}/branch-protections?pattern=${encodeURIComponent(pattern)}`)
      await loadIssueExtras()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function createTemplate(event: FormEvent) {
    event.preventDefault()
    setError(null)
    setMessage(null)
    try {
      if (editingTemplateId) {
        await api.patch(`${base}/issue-templates/${encodeURIComponent(editingTemplateId)}`, {
          name: templateName,
          title: templateTitle,
          body: templateBody,
        })
        setEditingTemplateId(null)
        setMessage(t("Issue template updated."))
      } else {
        await api.post(`${base}/issue-templates`, { name: templateName, title: templateTitle, body: templateBody })
        setMessage(t("Issue template created."))
      }
      setTemplateName('')
      setTemplateTitle('')
      setTemplateBody('')
      await loadIssueExtras()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  function editTemplate(template: IssueTemplate) {
    setEditingTemplateId(template.id)
    setTemplateName(template.name)
    setTemplateTitle(template.title)
    setTemplateBody(template.body)
  }

  function cancelTemplateEdit() {
    setEditingTemplateId(null)
    setTemplateName('')
    setTemplateTitle('')
    setTemplateBody('')
  }

  async function deleteTemplate(id: string) {
    setError(null)
    setMessage(null)
    try {
      await api.delete(`${base}/issue-templates/${id}`)
      await loadIssueExtras()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function createMilestone(event: FormEvent) {
    event.preventDefault()
    setError(null)
    setMessage(null)
    try {
      if (editingMilestoneNumber !== null) {
        await api.patch(`${base}/milestones/${editingMilestoneNumber}`, {
          title: milestoneTitle,
          description: milestoneDescription,
          dueOn: milestoneDue || null,
        })
        setEditingMilestoneNumber(null)
        setMessage(t("Milestone updated."))
      } else {
        await api.post(`${base}/milestones`, {
          title: milestoneTitle,
          description: milestoneDescription,
          dueOn: milestoneDue || null,
        })
        setMessage(t("Milestone created."))
      }
      setMilestoneTitle('')
      setMilestoneDescription('')
      setMilestoneDue('')
      await loadIssueExtras()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  function editMilestone(milestone: Milestone) {
    setEditingMilestoneNumber(milestone.number)
    setMilestoneTitle(milestone.title)
    setMilestoneDescription(milestone.description)
    setMilestoneDue(milestone.dueOn ? milestone.dueOn.slice(0, 10) : '')
  }

  function cancelMilestoneEdit() {
    setEditingMilestoneNumber(null)
    setMilestoneTitle('')
    setMilestoneDescription('')
    setMilestoneDue('')
  }

  async function deleteMilestone(number: number) {
    if (!window.confirm(t('Delete milestone #{number}?', { number }))) return
    setError(null)
    setMessage(null)
    try {
      await api.delete(`${base}/milestones/${number}`)
      setMessage(t("Milestone deleted."))
      await loadIssueExtras()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function toggleMilestone(milestone: Milestone) {
    setError(null)
    setMessage(null)
    try {
      await api.post(`${base}/milestones/${milestone.number}/state`, {
        state: milestone.state === 'open' ? 'closed' : 'open',
      })
      await loadIssueExtras()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function revokeGrant(actor: string) {
    setError(null)
    setMessage(null)
    try {
      await api.delete(`${base}/grants?actor=${encodeURIComponent(actor)}&reason=revoked-via-ui`)
      setMessage(t("Grant revoked; private cache purge queued on the remote instance."))
      await loadGrants()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  function resetLabelForm() {
    setEditingLabelId(null)
    setLabelName('')
    setLabelColor('6366f1')
    setLabelDescription('')
  }

  function editLabel(label: Label) {
    setEditingLabelId(label.id)
    setLabelName(label.name)
    setLabelColor(label.color)
    setLabelDescription(label.description)
  }

  async function saveLabel(event: FormEvent) {
    event.preventDefault()
    setError(null)
    setMessage(null)
    try {
      if (editingLabelId) {
        await api.patch<Label>(`${base}/labels/${encodeURIComponent(editingLabelId)}`, {
          name: labelName,
          color: labelColor,
          description: labelDescription,
        })
        setMessage(t("Label updated."))
      } else {
        await api.post<Label>(`${base}/labels`, {
          name: labelName,
          color: labelColor,
          description: labelDescription,
        })
        setMessage(t("Label created."))
      }
      resetLabelForm()
      await loadLabels()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function deleteLabel(label: Label) {
    if (!window.confirm(t('Delete label "{name}"? It will be removed from all issues.', { name: label.name }))) return
    setError(null)
    setMessage(null)
    try {
      await api.delete(`${base}/labels/${encodeURIComponent(label.id)}`)
      if (editingLabelId === label.id) resetLabelForm()
      setMessage(t("Label deleted."))
      await loadLabels()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  const activeGrants = grants.filter((grant) => !grant.revokedAt)

  return (
    <div className="settings-layout">
      <h2>{t("Repository settings")}</h2>
      <ErrorBanner message={error} />
      <SuccessBanner message={message} />
      <form className="card form-card" onSubmit={saveSettings}>
        <div className="form-grid">
          <label>
            <span>{t("Repository name")}</span>
            <input value={repoName} onChange={(e) => setRepoName(e.target.value)} required />
          </label>
          <label>
            <span>{t("Owner (username or organization slug)")}</span>
            <input value={repoOwner} onChange={(e) => setRepoOwner(e.target.value)} required />
          </label>
        </div>
        <label>
          <span>{t("Description")}</span>
          <textarea value={description} onChange={(e) => setDescription(e.target.value)} rows={2} maxLength={2000} />
        </label>
        <label>
          <span>{t("Homepage URL")}</span>
          <input value={homepageUrl} onChange={(e) => setHomepageUrl(e.target.value)} placeholder="https://example.com" maxLength={500} />
        </label>
        <label>
          <span>{t("Topics (comma-separated, max 10)")}</span>
          <input
            value={topics}
            onChange={(e) => setTopics(e.target.value)}
            placeholder="git, federation, golang"
          />
        </label>
        <div className="form-grid">
          <label>
            <span>{t("Visibility")}</span>
            <select value={visibility} onChange={(e) => setVisibility(e.target.value as 'public' | 'private')}>
              <option value="public">{t("Public")}</option>
              <option value="private">{t("Private")}</option>
            </select>
          </label>
          <label>
            <span>{t("Default branch")}</span>
            <input value={defaultBranch} onChange={(e) => setDefaultBranch(e.target.value)} />
          </label>
        </div>
        <label className="checkbox-row">
          <input type="checkbox" checked={acceptRemote} onChange={(e) => setAcceptRemote(e.target.checked)} />
          <span>{t("Allow remote actors to open issues and pull requests on this repository")}</span>
        </label>
        <label className="checkbox-row">
          <input type="checkbox" checked={archived} onChange={(e) => setArchived(e.target.checked)} />
          <span>{t("Archive repository (read-only: rejects Git pushes, issues, pull requests, reviews, and comments)")}</span>
        </label>
        {visibility === 'public' && repo.visibility === 'private' ? (
          <p className="warning-text">{t("Changing a private repository to public exposes its metadata and history.")}</p>
        ) : null}
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? t("Saving…") : t("Save settings")}
          </button>
        </div>
      </form>

      <section className="card form-card">
        <h2>{t("Labels")}</h2>
        <p className="muted">{t("Manage labels available to issues in this repository.")}</p>
        <form className="inline-form" onSubmit={saveLabel}>
          <input value={labelName} onChange={(e) => setLabelName(e.target.value)} placeholder={t("label name")} maxLength={50} required />
          <input
            value={labelColor}
            onChange={(e) => setLabelColor(e.target.value)}
            placeholder="6366f1"
            maxLength={7}
            aria-label={t("Label color (6-digit hex)")}
            style={{ maxWidth: '8rem' }}
          />
          <input
            value={labelDescription}
            onChange={(e) => setLabelDescription(e.target.value)}
            placeholder={t("description (optional)")}
            maxLength={200}
          />
          <button type="submit" className="btn btn-primary">
            {editingLabelId ? t("Update label") : t("Add label")}
          </button>
          {editingLabelId ? (
            <button type="button" className="btn" onClick={resetLabelForm}>{t("Cancel")} </button>
          ) : null}
        </form>
        {labels.length === 0 ? (
          <p className="muted">{t("No labels yet.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th>{t("Label")}</th>
                  <th>{t("Description")}</th>
                  <th>{t("Color")}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {labels.map((label) => (
                  <tr key={label.id}>
                    <td>
                      <span className="badge label-chip" style={{ borderLeft: `4px solid #${label.color}` }}>
                        {label.name}
                      </span>
                    </td>
                    <td>{label.description || <span className="muted">—</span>}</td>
                    <td>
                      <code>#{label.color}</code>
                    </td>
                    <td>
                      <div className="button-row">
                        <button type="button" className="btn btn-small" onClick={() => editLabel(label)}>{t("Edit")} </button>
                        <button type="button" className="btn btn-small btn-danger" onClick={() => void deleteLabel(label)}>{t("Delete")} </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card">
        <h2>{t("Collaborators")}</h2>
        <p className="muted">{t("Local users with access to this repository. Remote actors can be granted access through the federation API.")}</p>
        <form className="inline-form" onSubmit={addMember}>
          <input value={memberUsername} onChange={(e) => setMemberUsername(e.target.value)} placeholder="username" required />
          <select value={memberRole} onChange={(e) => setMemberRole(e.target.value)}>
            <option value="read">{t("read")}</option>
            <option value="write">{t("write")}</option>
            <option value="admin">{t("admin")}</option>
          </select>
          <button type="submit" className="btn btn-primary">{t("Add collaborator")} </button>
        </form>
        {members.length === 0 ? (
          <p className="muted">{t("No collaborators yet.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th>{t("User")}</th>
                  <th>{t("Role")}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {members.map((member) => (
                  <tr key={member.actor.id}>
                    <td>
                      <Link to={`/users/${member.actor.username}`}>{member.actor.username}</Link>
                    </td>
                    <td>{t(member.role)}</td>
                    <td>
                      <button type="button" className="btn btn-small btn-danger" onClick={() => removeMember(member.actor.username)}>{t("Remove")} </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card">
        <h2>{t("Branch protection")}</h2>
        <p className="muted">{t("Require approving reviews on the current head commit before a pull request can be merged into a matching branch. Patterns support shell-style wildcards such as")} <code>main</code> {t("or")} <code>release/*</code>.
        </p>
        <form className="inline-form" onSubmit={saveProtection}>
          <input
            value={protectionPattern}
            onChange={(e) => setProtectionPattern(e.target.value)}
            placeholder="main"
            aria-label={t("Branch pattern")}
            required
          />
          <input
            type="number"
            min={0}
            max={20}
            value={protectionApprovals}
            onChange={(e) => setProtectionApprovals(e.target.value)}
            aria-label={t("Required approvals")}
            style={{ width: '110px' }}
            required
          />
          <input
            value={protectionChecks}
            onChange={(e) => setProtectionChecks(e.target.value)}
            placeholder={t("Required checks (e.g. ci/build)")}
            aria-label={t("Required status checks")}
          />
          <input
            value={protectionReviewers}
            onChange={(e) => setProtectionReviewers(e.target.value)}
            placeholder={t("Required reviewers (comma-separated usernames/URIs)")}
            aria-label={t("Required reviewers")}
          />
          <button type="submit" className="btn btn-primary">{t("Save protection")} </button>
        </form>
        {protections.length === 0 ? (
          <p className="muted small">{t("No branch protections configured.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>{t("Pattern")}</th><th>{t("Required approvals")}</th><th>{t("Required checks")}</th><th>{t("Required reviewers")}</th><th /></tr>
              </thead>
              <tbody>
                {protections.map((protection) => (
                  <tr key={protection.pattern}>
                    <td><code>{protection.pattern}</code></td>
                    <td>{protection.requiredApprovals}</td>
                    <td>{(protection.requiredChecks || []).join(', ') || '—'}</td>
                    <td>{(protection.requiredReviewers || []).join(', ') || '—'}</td>
                    <td>
                      <button type="button" className="btn btn-small btn-danger" onClick={() => deleteProtection(protection.pattern)}>{t("Remove")} </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card">
        <h2>{t("Tag protection")}</h2>
        <p className="muted">{t("Reject pushes that create, update, or delete matching tags (shell-style wildcards such as")} <code>v*</code> {t("or")} <code>release-*</code>).</p>
        <form className="inline-form" onSubmit={saveTagProtection}>
          <input
            value={tagPattern}
            onChange={(e) => setTagPattern(e.target.value)}
            placeholder="release-*"
            aria-label={t("Tag pattern")}
            required
          />
          <button type="submit" className="btn btn-primary">{t("Save tag protection")}</button>
        </form>
        {tagProtections.length === 0 ? (
          <p className="muted small">{t("No protected tags configured.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead><tr><th>{t("Pattern")}</th><th>{t("Created")}</th><th /></tr></thead>
              <tbody>
                {tagProtections.map((protection) => (
                  <tr key={protection.pattern}>
                    <td><code>{protection.pattern}</code></td>
                    <td>{formatDate(protection.createdAt)}</td>
                    <td>
                      <button type="button" className="btn btn-small btn-danger" onClick={() => void deleteTagProtection(protection.pattern)}>{t("Remove")} </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="card form-card">
        <h2>{t("Issue templates")}</h2>
        <p className="muted">{t("Templates prefill the new-issue form. Available to repository writers and admins.")}</p>
        <form className="form-stack" onSubmit={createTemplate}>
          <div className="form-grid">
            <label>
              <span>{t("Name")}</span>
              <input value={templateName} onChange={(e) => setTemplateName(e.target.value)} placeholder="bug-report" required />
            </label>
            <label>
              <span>{t("Default title")}</span>
              <input value={templateTitle} onChange={(e) => setTemplateTitle(e.target.value)} placeholder="Bug: " />
            </label>
          </div>
          <label>
            <span>{t("Default body")}</span>
            <textarea value={templateBody} onChange={(e) => setTemplateBody(e.target.value)} rows={3} placeholder={t("Steps to reproduce…")} />
          </label>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary">
              {editingTemplateId ? t("Update template") : t("Create template")}
            </button>
            {editingTemplateId ? (
              <button type="button" className="btn" onClick={cancelTemplateEdit}>{t("Cancel")} </button>
            ) : null}
          </div>
        </form>
        {templates.length > 0 ? (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>{t("Name")}</th><th>{t("Default title")}</th><th /></tr>
              </thead>
              <tbody>
                {templates.map((template) => (
                  <tr key={template.id}>
                    <td>{template.name}</td>
                    <td>{template.title || '—'}</td>
                    <td>
                      <div className="button-row">
                        <button type="button" className="btn btn-small" onClick={() => editTemplate(template)}>{t("Edit")} </button>
                        <button type="button" className="btn btn-small btn-danger" onClick={() => deleteTemplate(template.id)}>{t("Delete")} </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <p className="muted small">{t("No templates yet.")}</p>
        )}
      </section>

      <section className="card form-card">
        <h2>{t("Milestones")}</h2>
        <form className="form-stack" onSubmit={createMilestone}>
          <div className="form-grid">
            <label>
              <span>{t("Title")}</span>
              <input value={milestoneTitle} onChange={(e) => setMilestoneTitle(e.target.value)} placeholder="v1.0" required />
            </label>
            <label>
              <span>{t("Due date")}</span>
              <input type="date" value={milestoneDue} onChange={(e) => setMilestoneDue(e.target.value)} />
            </label>
          </div>
          <label>
            <span>{t("Description")}</span>
            <textarea value={milestoneDescription} onChange={(e) => setMilestoneDescription(e.target.value)} rows={2} />
          </label>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary">
              {editingMilestoneNumber !== null ? t("Update milestone") : t("Create milestone")}
            </button>
            {editingMilestoneNumber !== null ? (
              <button type="button" className="btn" onClick={cancelMilestoneEdit}>{t("Cancel")} </button>
            ) : null}
          </div>
        </form>
        {milestones.length === 0 ? (
          <p className="muted small">{t("No milestones yet.")}</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr><th>#</th><th>{t("Title")}</th><th>{t("State")}</th><th>{t("Due")}</th><th /></tr>
              </thead>
              <tbody>
                {milestones.map((milestone) => (
                  <tr key={milestone.id}>
                    <td>{milestone.number}</td>
                    <td>{milestone.title}</td>
                    <td>{t(milestone.state)}</td>
                    <td>{milestone.dueOn || '—'}</td>
                    <td>
                      <div className="button-row">
                        <button type="button" className="btn btn-small" onClick={() => toggleMilestone(milestone)}>
                          {milestone.state === 'open' ? t("Close") : t("Reopen")}
                        </button>
                        <button type="button" className="btn btn-small" onClick={() => editMilestone(milestone)}>{t("Edit")} </button>
                        <button type="button" className="btn btn-small btn-danger" onClick={() => void deleteMilestone(milestone.number)}>{t("Delete")} </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {repo.visibility === 'private' ? (
        <section className="card form-card">
          <h2>{t("Remote federation grants")}</h2>
          <p className="muted">{t("Remote actors with read or write access. Grants are delivered privately to the actor's home instance. Remote actors can never hold admin or ownership.")} </p>
          <form className="inline-form" onSubmit={addGrant}>
            <input
              value={grantActor}
              onChange={(e) => setGrantActor(e.target.value)}
              placeholder="https://other.example/users/alice"
              required
            />
            <select value={grantRole} onChange={(e) => setGrantRole(e.target.value)}>
              <option value="read">{t("read")}</option>
              <option value="write">{t("write")}</option>
            </select>
            <button type="submit" className="btn btn-primary">{t("Grant access")} </button>
          </form>
          {activeGrants.length === 0 ? (
            <p className="muted">{t("No active remote grants.")}</p>
          ) : (
            <div className="table-wrap">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>{t("Actor")}</th>
                    <th>{t("Role")}</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {activeGrants.map((grant) => (
                    <tr key={grant.id}>
                      <td className="mono-wrap">{grant.actor}</td>
                      <td>{t(grant.role)}</td>
                      <td>
                        <button type="button" className="btn btn-small btn-danger" onClick={() => revokeGrant(grant.actor)}>{t("Revoke")} </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      ) : null}

      <DeployKeysSettings base={base} />
      <WebhooksSettings base={base} />
      <section className="card form-card">
        <h2>{t("Git LFS locks")}</h2>
        <p className="muted">{t("View and manage file locks created by git lfs lock.")}</p>
        {lfsLocks.length === 0 ? (
          <p className="muted small">{t("No LFS locks.")}</p>
        ) : (
          <table className="table">
            <thead><tr><th>{t("Path")}</th><th>{t("Owner")}</th><th>{t("Locked")}</th><th /></tr></thead>
            <tbody>
              {lfsLocks.map((lock) => (
                <tr key={lock.id}>
                  <td className="mono-wrap">{lock.path}</td>
                  <td>{lock.owner.name}</td>
                  <td>{formatDate(lock.locked_at)}</td>
                  <td><button type="button" className="btn btn-small btn-danger" onClick={() => void unlockLFSLock(lock.id)}>{t("Unlock")} </button></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <form className="inline-form" onSubmit={createLFSLock}>
          <input value={lfsLockPath} onChange={(e) => setLfsLockPath(e.target.value)} placeholder="assets/model.bin" required />
          <button type="submit" className="btn btn-small">{t("Create lock")} </button>
        </form>
      </section>
      <section className="card form-card danger-zone">
        <h2>{t("Delete repository")}</h2>
        <p className="muted">{t("Soft-deletes the repository. This cannot be undone from the UI.")}</p>
        <button type="button" className="btn btn-danger" onClick={() => void deleteRepository()} disabled={busy}>{t("Delete repository")} </button>
      </section>
    </div>
  )
}
