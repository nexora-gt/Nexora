import { t } from './i18n'
import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import { api, errorMessage } from './api'
import { useAuth } from './auth'
import { ActorLink, CopyButton, EmptyState, ErrorBanner, LoadingBlock, PageHeader, SuccessBanner, timeAgo } from './components'

interface Snippet {
  id: string
  author: string
  title: string
  filename: string
  content: string
  visibility: 'public' | 'private'
  createdAt: string
  updatedAt: string
}

export function SnippetsPage() {
  const { actor } = useAuth()
  const [snippets, setSnippets] = useState<Snippet[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const [title, setTitle] = useState('')
  const [filename, setFilename] = useState('')
  const [content, setContent] = useState('')
  const [visibility, setVisibility] = useState<'public' | 'private'>('public')
  const [busy, setBusy] = useState(false)
  const [showForm, setShowForm] = useState(false)
  const [editingId, setEditingId] = useState<string | null>(null)

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const data = await api.get<{ snippets: Snippet[] }>('/api/v1/snippets')
      setSnippets(data.snippets || [])
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  async function createSnippet(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      if (editingId) {
        await api.patch(`/api/v1/snippets/${encodeURIComponent(editingId)}`, { title, filename, content, visibility })
      } else {
        await api.post('/api/v1/snippets', { title, filename, content, visibility })
      }
      setTitle('')
      setFilename('')
      setContent('')
      setVisibility('public')
      setEditingId(null)
      setShowForm(false)
      setMessage(editingId ? t('Snippet updated.') : t('Snippet created.'))
      await load()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function deleteSnippet(id: string) {
    if (!window.confirm(t("Delete this snippet?"))) return
    setError(null)
    try {
      await api.delete(`/api/v1/snippets/${encodeURIComponent(id)}`)
      await load()
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  return (
    <div>
      <PageHeader
        title={t("Snippets")}
        subtitle={t("Share small code snippets hosted on this instance.")}
        actions={
          actor ? (
            <button
              type="button"
              className="btn btn-primary"
              onClick={() => {
                if (showForm) {
                  setEditingId(null)
                  setTitle('')
                  setFilename('')
                  setContent('')
                  setVisibility('public')
                }
                setShowForm((v) => !v)
              }}
            >
              {showForm ? t("Close") : t("New snippet")}
            </button>
          ) : (
            <Link to="/login" className="btn">{t("Sign in to create")} </Link>
          )
        }
      />
      <ErrorBanner message={error} />
      <SuccessBanner message={message} />
      {showForm && actor ? (
        <form className="card form-card" onSubmit={createSnippet}>
          <h2>{editingId ? t("Edit snippet") : t("Create a snippet")}</h2>
          <div className="form-grid">
            <label>
              <span>{t("Title")}</span>
              <input value={title} onChange={(e) => setTitle(e.target.value)} maxLength={150} required />
            </label>
            <label>
              <span>{t("Filename")}</span>
              <input value={filename} onChange={(e) => setFilename(e.target.value)} placeholder="main.go" />
            </label>
          </div>
          <label>
            <span>{t("Content")}</span>
            <textarea value={content} onChange={(e) => setContent(e.target.value)} rows={10} required />
          </label>
          <label>
            <span>{t("Visibility")}</span>
            <select value={visibility} onChange={(e) => setVisibility(e.target.value as 'public' | 'private')}>
              <option value="public">{t("Public")}</option>
              <option value="private">{t("Private")}</option>
            </select>
          </label>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={busy}>
              {busy ? t("Saving…") : editingId ? t("Save changes") : t("Create snippet")}
            </button>
            {editingId ? (
              <button
                type="button"
                className="btn"
                onClick={() => {
                  setEditingId(null)
                  setShowForm(false)
                  setTitle('')
                  setFilename('')
                  setContent('')
                  setVisibility('public')
                }}
              >{t("Cancel")} </button>
            ) : null}
          </div>
        </form>
      ) : null}
      {loading ? (
        <LoadingBlock />
      ) : snippets.length === 0 ? (
        <EmptyState title={t("No snippets yet")}>
          <p className="muted">{t("Create a snippet to share code with others.")}</p>
        </EmptyState>
      ) : (
        <div className="release-list">
          {snippets.map((snippet) => {
            const canDelete = Boolean(actor && (actor.uri === snippet.author || actor.isAdmin))
            return (
              <article key={snippet.id} className="card release-card">
                <div className="release-head">
                  <div>
                    <h2>{snippet.title}</h2>
                    <p className="muted small">
                      <ActorLink uri={snippet.author} /> · {timeAgo(snippet.createdAt)} ·{' '}
                      {snippet.visibility === 'private' ? t("private") : t("public")}
                      {snippet.filename ? (
                        <>
                          {' '}
                          · <code>{snippet.filename}</code>
                        </>
                      ) : null}
                    </p>
                  </div>
                  <div className="button-row">
                    <CopyButton value={snippet.content} label={t("Copy code")} />
                    {canDelete ? (
                      <>
                        <button
                          type="button"
                          className="btn btn-small"
                          onClick={() => {
                            setEditingId(snippet.id)
                            setTitle(snippet.title)
                            setFilename(snippet.filename)
                            setContent(snippet.content)
                            setVisibility(snippet.visibility)
                            setShowForm(true)
                            window.scrollTo({ top: 0, behavior: 'smooth' })
                          }}
                        >{t("Edit")} </button>
                        <button type="button" className="btn btn-small btn-danger" onClick={() => void deleteSnippet(snippet.id)}>{t("Delete")} </button>
                      </>
                    ) : null}
                  </div>
                </div>
                <pre className="snippet-code">
                  <code>{snippet.content}</code>
                </pre>
              </article>
            )
          })}
        </div>
      )}
    </div>
  )
}
