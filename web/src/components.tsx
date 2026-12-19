import { getLocale, t } from './i18n'
import { useState, type ReactNode } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { Link } from 'react-router-dom'
import type { Repository } from './types'

export function formatDate(value?: string): string {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleString(getLocale() === 'ja' ? 'ja-JP' : undefined, {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })
}

export function timeAgo(value?: string): string {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  const seconds = Math.floor((Date.now() - date.getTime()) / 1000)
  if (seconds < 60) return t('just now')
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return t('{n}m ago', { n: minutes })
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return t('{n}h ago', { n: hours })
  const days = Math.floor(hours / 24)
  if (days < 30) return t('{n}d ago', { n: days })
  return formatDate(value)
}

export function actorHandle(uri: string): string {
  try {
    const url = new URL(uri)
    const parts = url.pathname.split('/').filter(Boolean)
    const username = parts[parts.length - 1] || uri
    return `${username}@${url.host}`
  } catch {
    return uri
  }
}

export function isLocalHandle(uri: string): boolean {
  try {
    const url = new URL(uri)
    return url.host === window.location.host
  } catch {
    return false
  }
}

export function ActorLink({ uri }: { uri: string }) {
  const handle = actorHandle(uri)
  const local = isLocalHandle(uri)
  if (local) {
    const username = handle.split('@')[0]
    let target = `/users/${username}`
    try {
      const url = new URL(uri)
      if (url.pathname.startsWith('/orgs/')) target = `/orgs/${username}`
    } catch {
      // keep user link for non-URL actor URIs
    }
    return (
      <Link to={target} className="actor-link" title={uri}>
        {handle}
      </Link>
    )
  }
  return (
    <span className="actor-link remote" title={uri}>
      {handle} <span className="remote-badge">{t("remote")}</span>
    </span>
  )
}

export function Avatar({ name, src, size = 'md' }: { name: string; src?: string; size?: 'sm' | 'md' | 'lg' }) {
  const initial = (name || '?').trim().charAt(0).toUpperCase()
  if (src) {
    return <img className={`avatar avatar-${size}`} src={src} alt="" />
  }
  return <span className={`avatar avatar-${size}`}>{initial}</span>
}

export function VisibilityBadge({ visibility }: { visibility: string }) {
  return <span className={`badge badge-${visibility}`}>{t(visibility)}</span>
}

export function StateBadge({ state }: { state: string }) {
  return <span className={`badge badge-state-${state}`}>{t(state)}</span>
}

export function CopyButton({ value, label = t('Copy') }: { value: string; label?: string }) {
  const [copied, setCopied] = useState(false)
  async function copy() {
    try {
      await navigator.clipboard.writeText(value)
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1800)
    } catch {
      setCopied(false)
    }
  }
  return (
    <button type="button" className="btn btn-small" onClick={copy}>
      {copied ? t('Copied') : label}
    </button>
  )
}

export function ErrorBanner({ message }: { message?: string | null }) {
  if (!message) return null
  return (
    <div className="banner banner-error" role="alert">
      {message}
    </div>
  )
}

export function SuccessBanner({ message }: { message?: string | null }) {
  if (!message) return null
  return (
    <div className="banner banner-success" role="status">
      {message}
    </div>
  )
}

export function LoadingBlock({ label = t('Loading…') }: { label?: string }) {
  return <div className="loading-block">{label}</div>
}

export function EmptyState({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="empty-state">
      <h3>{title}</h3>
      {children ? <div>{children}</div> : null}
    </div>
  )
}

export function PageHeader({ title, subtitle, actions }: { title: ReactNode; subtitle?: ReactNode; actions?: ReactNode }) {
  return (
    <header className="page-header">
      <div>
        <h1>{title}</h1>
        {subtitle ? <p className="page-subtitle">{subtitle}</p> : null}
      </div>
      {actions ? <div className="page-actions">{actions}</div> : null}
    </header>
  )
}

export function RepoCard({ repo }: { repo: Repository }) {
  return (
    <article className="card repo-card">
      <div className="repo-card-head">
        <Link to={`/${repo.owner.username}/${repo.name}`} className="repo-card-title">
          {repo.owner.username}/{repo.name}
        </Link>
        <VisibilityBadge visibility={repo.visibility} />
      </div>
      {repo.description ? <p className="muted">{repo.description}</p> : <p className="muted">{t("No description.")}</p>}
      <div className="repo-card-meta">
        <span className="instance-pill">{repo.owner.domain}</span>
        <span>{t("Updated")} {timeAgo(repo.updatedAt)}</span>
        {repo.viewerRole ? <span className="role-chip">{t(repo.viewerRole)}</span> : null}
      </div>
    </article>
  )
}

export function PatchView({ patch }: { patch: string }) {
  if (!patch || !patch.trim()) {
    return <div className="empty-state">{t("No textual diff.")}</div>
  }
  const lines = patch.split('\n')
  return (
    <pre className="diff-view" aria-label={t("Patch")}>
      {lines.map((line, index) => {
        let cls = 'diff-line'
        if (line.startsWith('+++') || line.startsWith('---') || line.startsWith('diff --git') || line.startsWith('index ')) {
          cls += ' diff-meta'
        } else if (line.startsWith('@@')) {
          cls += ' diff-hunk'
        } else if (line.startsWith('+')) {
          cls += ' diff-add'
        } else if (line.startsWith('-')) {
          cls += ' diff-del'
        }
        return (
          <span key={index} className={cls}>
            {line + '\n'}
          </span>
        )
      })}
    </pre>
  )
}

export interface MarkdownRepoContext {
  owner: string
  name: string
  branch: string
}

export function TextBlock({ text, repo }: { text: string; repo?: MarkdownRepoContext }) {
  if (!text || !text.trim()) {
    return <p className="muted">{t("No description provided.")}</p>
  }
  const resolveHref = (href?: string) => {
    if (!href || !repo) return href
    if (/^[a-z][a-z0-9+.-]*:/i.test(href) || href.startsWith('/') || href.startsWith('#')) return href
    const [pathPart, hash] = href.split('#', 2)
    const normalized = pathPart.replace(/^\.\//, '')
    if (!normalized) return href
    const target = `/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}/blob/${encodeURIComponent(repo.branch)}?path=${encodeURIComponent(normalized)}`
    return hash ? `${target}#${hash}` : target
  }
  const resolveSrc = (src?: string) => {
    if (!src || !repo) return src
    if (/^[a-z][a-z0-9+.-]*:/i.test(src) || src.startsWith('/')) return src
    const normalized = src.replace(/^\.\//, '')
    return `/api/v1/repos/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}/raw?ref=${encodeURIComponent(repo.branch)}&path=${encodeURIComponent(normalized)}`
  }
  return (
    <div className="prose markdown-body">
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        skipHtml
        components={{
          a: ({ node: _node, href, children, ...props }) => {
            const resolved = resolveHref(href)
            const external = typeof resolved === 'string' && /^https?:\/\//i.test(resolved)
            return (
              <a href={resolved} {...props} target={external ? '_blank' : undefined} rel={external ? 'noreferrer noopener' : undefined}>
                {children}
              </a>
            )
          },
          img: ({ node: _node, src, alt, ...props }) => (
            <img src={resolveSrc(src)} alt={alt || ''} loading="lazy" {...props} />
          ),
        }}
      >
        {text}
      </ReactMarkdown>
    </div>
  )
}
