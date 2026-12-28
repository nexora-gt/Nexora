import { t } from './i18n'
import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { api, errorMessage } from './api'
import { ActorLink, EmptyState, ErrorBanner, LoadingBlock, PageHeader, SuccessBanner, TextBlock, timeAgo } from './components'
import { useRepo } from './repo_pages'

interface WikiPage {
  id: string
  slug: string
  title: string
  body: string
  author: string
  createdAt: string
  updatedAt: string
}

function wikiBase(owner: string, repo: string): string {
  return `/api/v1/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/wiki`
}

export function WikiPage() {
  const { repo, canWrite } = useRepo()
  const { slug = '' } = useParams()
  const navigate = useNavigate()
  const base = wikiBase(repo.owner.username, repo.name)
  const [pages, setPages] = useState<WikiPage[]>([])
  const [page, setPage] = useState<WikiPage | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const [editing, setEditing] = useState(false)
  const [editSlug, setEditSlug] = useState('')
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const [busy, setBusy] = useState(false)
  const [searchQuery, setSearchQuery] = useState('')
  const [searchResults, setSearchResults] = useState<WikiPage[] | null>(null)
  const [revisions, setRevisions] = useState<Array<{ id: string; title: string; body: string; author: string; createdAt: string }>>([])
  const [showRevisions, setShowRevisions] = useState(false)
  const [selectedRevision, setSelectedRevision] = useState<{ id: string; title: string; body: string; author: string; createdAt: string } | null>(null)
  const [diffText, setDiffText] = useState<string | null>(null)

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const list = await api.get<{ pages: WikiPage[] }>(base)
      setPages(list.pages || [])
      if (slug) {
        const current = await api.get<WikiPage>(`${base}/${encodeURIComponent(slug)}`)
        setPage(current)
        setEditSlug(current.slug)
        setTitle(current.title)
        setBody(current.body)
      } else {
        setPage(null)
      }
    } catch (err) {
      setError(errorMessage(err))
      setPage(null)
    } finally {
      setLoading(false)
    }
  }, [base, slug])

  useEffect(() => {
    setEditing(false)
    setMessage(null)
    void load()
  }, [load])

  async function savePage(event: FormEvent) {
    event.preventDefault()
    const targetSlug = (editSlug || slug).trim().toLowerCase()
    if (!targetSlug) {
      setError(t("Slug is required."))
      return
    }
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      await api.put(`${base}/${encodeURIComponent(targetSlug)}`, { title, body })
      setEditing(false)
      setMessage(t("Wiki page saved."))
      if (!slug) navigate(`/${repo.owner.username}/${repo.name}/wiki/${targetSlug}`)
      else await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function searchWiki(event: FormEvent) {
    event.preventDefault()
    if (!searchQuery.trim()) {
      setSearchResults(null)
      return
    }
    setError(null)
    try {
      const data = await api.get<{ pages: WikiPage[] }>(
        `/api/v1/repos/${encodeURIComponent(repo.owner.username)}/${encodeURIComponent(repo.name)}/wiki-search?q=${encodeURIComponent(searchQuery.trim())}`,
      )
      setSearchResults(data.pages || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function toggleRevisions() {
    if (!page) return
    setError(null)
    try {
      const data = await api.get<{ revisions: Array<{ id: string; title: string; body: string; author: string; createdAt: string }> }>(
        `${base}/${encodeURIComponent(page.slug)}/revisions`,
      )
      setRevisions(data.revisions || [])
      setShowRevisions((v) => !v)
      setSelectedRevision(null)
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function showRevisionDiff(rev: { id: string; title: string; body: string; author: string; createdAt: string }) {
    setSelectedRevision(rev)
    setDiffText(null)
    if (!page) return
    try {
      const data = await api.get<{ diff: string }>(
        `${base}/${encodeURIComponent(page.slug)}/revisions/${encodeURIComponent(rev.id)}/diff`,
      )
      setDiffText(data.diff)
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function deletePage() {
    if (!page || !window.confirm(t('Delete wiki page "{title}"?', { title: page.title }))) return
    setBusy(true)
    setError(null)
    try {
      await api.delete(`${base}/${encodeURIComponent(page.slug)}`)
      navigate(`/${repo.owner.username}/${repo.name}/wiki`)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div>
      <PageHeader
        title={page ? page.title : t("Wiki")}
        subtitle={t("Repository documentation pages")}
      />
      {page ? (
        <p className="muted small">
          <ActorLink uri={page.author} /> {t("· updated")} {timeAgo(page.updatedAt)}
        </p>
      ) : null}
      <ErrorBanner message={error} />
      <SuccessBanner message={message} />
      <div className="button-row">
        {canWrite && !editing ? (
          <button type="button" className="btn btn-primary" onClick={() => setEditing(true)}>
            {page ? t("Edit page") : t("New page")}
          </button>
        ) : null}
        {page && canWrite && !editing ? (
          <button type="button" className="btn btn-danger" onClick={() => void deletePage()} disabled={busy}>{t("Delete")} </button>
        ) : null}
        {page ? (
          <button type="button" className="btn" onClick={() => void toggleRevisions()}>
            {showRevisions ? t("Hide history") : t("History")}
          </button>
        ) : null}
        <Link to={`/${repo.owner.username}/${repo.name}/wiki`} className="btn">{t("All pages")} </Link>
      </div>
      <form className="inline-form" onSubmit={searchWiki}>
        <input
          value={searchQuery}
          onChange={(e) => setSearchQuery(e.target.value)}
          placeholder={t("Search wiki pages…")}
          aria-label={t("Search wiki pages")}
        />
        <button type="submit" className="btn btn-small">{t("Search")} </button>
      </form>
      {searchResults ? (
        <section className="card">
          <h2>{t("Search results")}</h2>
          {searchResults.length === 0 ? (
            <p className="muted">{t("No matching wiki pages.")}</p>
          ) : (
            <div className="search-list">
              {searchResults.map((item) => (
                <Link key={item.id} to={`/${repo.owner.username}/${repo.name}/wiki/${item.slug}`} className="search-result-row">
                  <strong>{item.title}</strong> <span className="muted small">/{item.slug}</span>
                </Link>
              ))}
            </div>
          )}
        </section>
      ) : null}
      {showRevisions && page ? (
        <section className="card">
          <h2>{t("Revision history")}</h2>
          {revisions.length === 0 ? (
            <p className="muted">{t("No revisions recorded yet.")}</p>
          ) : (
            <div className="search-list">
              {revisions.map((rev) => (
                <button
                  key={rev.id}
                  type="button"
                  className="search-result-row"
                  onClick={() => void showRevisionDiff(rev)}
                >
                  <strong>{rev.title}</strong> <span className="muted small">{timeAgo(rev.createdAt)}</span>
                  <div className="muted small"><ActorLink uri={rev.author} /></div>
                </button>
              ))}
            </div>
          )}
          {selectedRevision ? (
            <div className="card">
              <h3>{selectedRevision.title} <span className="muted small">{timeAgo(selectedRevision.createdAt)}</span></h3>
              {diffText !== null ? (
                <pre className="code-block">{diffText || t("No changes from the previous revision.")}</pre>
              ) : null}
              <TextBlock text={selectedRevision.body} />
            </div>
          ) : null}
        </section>
      ) : null}

      {editing && canWrite ? (
        <form className="card form-card" onSubmit={savePage}>
          <h2>{page ? t("Edit wiki page") : t("New wiki page")}</h2>
          <label>
            <span>{t("Slug")}</span>
            <input
              value={editSlug}
              onChange={(e) => setEditSlug(e.target.value)}
              placeholder="getting-started"
              disabled={Boolean(page)}
              required
            />
          </label>
          <label>
            <span>{t("Title")}</span>
            <input value={title} onChange={(e) => setTitle(e.target.value)} required />
          </label>
          <label>
            <span>{t("Content")}</span>
            <textarea value={body} onChange={(e) => setBody(e.target.value)} rows={14} />
          </label>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={busy}>
              {busy ? t("Saving…") : t("Save page")}
            </button>
            <button type="button" className="btn" onClick={() => setEditing(false)}>{t("Cancel")} </button>
          </div>
        </form>
      ) : null}

      {loading ? (
        <LoadingBlock />
      ) : page ? (
        <section className="card">
          {page.body ? <TextBlock text={page.body} /> : <p className="muted">{t("This page has no content yet.")}</p>}
        </section>
      ) : slug ? (
        <EmptyState title={t("Wiki page not found")} />
      ) : pages.length === 0 ? (
        <EmptyState title={t("No wiki pages yet")}>
          <p className="muted">{t("Create the first page to document this repository.")}</p>
        </EmptyState>
      ) : (
        <div className="card search-list">
          {pages.map((item) => (
            <Link key={item.id} to={`/${repo.owner.username}/${repo.name}/wiki/${item.slug}`} className="search-result-row">
              <strong>{item.title}</strong> <span className="muted small">/{item.slug}</span>
              <div className="muted small">{t("updated")} {timeAgo(item.updatedAt)}</div>
            </Link>
          ))}
        </div>
      )}
    </div>
  )
}
