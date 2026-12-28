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
  forkedFromId?: string
  createdAt: string
  updatedAt: string
}

interface SnippetComment {
  id: string
  snippetId: string
  author: string
  body: string
  createdAt: string
}

interface SnippetRevision {
  id: string
  title: string
  filename: string
  content: string
  visibility: string
  author: string
  createdAt: string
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
  const [openComments, setOpenComments] = useState<string | null>(null)
  const [comments, setComments] = useState<SnippetComment[]>([])
  const [commentBody, setCommentBody] = useState('')
  const [openRevisions, setOpenRevisions] = useState<string | null>(null)
  const [revisions, setRevisions] = useState<SnippetRevision[]>([])
  const [editingCommentId, setEditingCommentId] = useState<string | null>(null)
  const [editCommentBody, setEditCommentBody] = useState('')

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

  async function toggleComments(snippetId: string) {
    if (openComments === snippetId) {
      setOpenComments(null)
      return
    }
    setError(null)
    try {
      const data = await api.get<{ comments: SnippetComment[] }>(`/api/v1/snippets/${encodeURIComponent(snippetId)}/comments`)
      setComments(data.comments || [])
      setOpenComments(snippetId)
      setCommentBody('')
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function addComment(event: FormEvent, snippetId: string) {
    event.preventDefault()
    setError(null)
    try {
      await api.post(`/api/v1/snippets/${encodeURIComponent(snippetId)}/comments`, { body: commentBody })
      setCommentBody('')
      const data = await api.get<{ comments: SnippetComment[] }>(`/api/v1/snippets/${encodeURIComponent(snippetId)}/comments`)
      setComments(data.comments || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function saveCommentEdit(event: FormEvent, snippetId: string, commentId: string) {
    event.preventDefault()
    setError(null)
    try {
      await api.patch(`/api/v1/snippets/${encodeURIComponent(snippetId)}/comments/${encodeURIComponent(commentId)}`, {
        body: editCommentBody,
      })
      setEditingCommentId(null)
      setEditCommentBody('')
      const data = await api.get<{ comments: SnippetComment[] }>(`/api/v1/snippets/${encodeURIComponent(snippetId)}/comments`)
      setComments(data.comments || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function deleteComment(snippetId: string, commentId: string) {
    setError(null)
    try {
      await api.delete(`/api/v1/snippets/${encodeURIComponent(snippetId)}/comments/${encodeURIComponent(commentId)}`)
      const data = await api.get<{ comments: SnippetComment[] }>(`/api/v1/snippets/${encodeURIComponent(snippetId)}/comments`)
      setComments(data.comments || [])
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function toggleRevisions(snippetId: string) {
    if (openRevisions === snippetId) {
      setOpenRevisions(null)
      return
    }
    setError(null)
    try {
      const data = await api.get<{ revisions: SnippetRevision[] }>(`/api/v1/snippets/${encodeURIComponent(snippetId)}/revisions`)
      setRevisions(data.revisions || [])
      setOpenRevisions(snippetId)
    } catch (err) {
      setError(errorMessage(err))
    }
  }

  async function forkSnippet(snippetId: string) {
    setError(null)
    setMessage(null)
    try {
      await api.post(`/api/v1/snippets/${encodeURIComponent(snippetId)}/fork`)
      setMessage(t("Snippet forked."))
      await load()
    } catch (err) {
      setError(errorMessage(err))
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
                    <button type="button" className="btn btn-small" onClick={() => void toggleComments(snippet.id)}>
                      {openComments === snippet.id ? t("Hide comments") : t("Comments")}
                    </button>
                    <button type="button" className="btn btn-small" onClick={() => void toggleRevisions(snippet.id)}>
                      {openRevisions === snippet.id ? t("Hide history") : t("History")}
                    </button>
                    {actor ? (
                      <button type="button" className="btn btn-small" onClick={() => void forkSnippet(snippet.id)}>{t("Fork")} </button>
                    ) : null}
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
                {openComments === snippet.id ? (
                  <div className="card">
                    <h3>{t("Comments")}</h3>
                    {comments.length === 0 ? <p className="muted small">{t("No comments yet.")}</p> : (
                      <div className="comment-list">
                        {comments.map((comment) => (
                          <article key={comment.id} className="comment-item">
                            <div className="comment-head">
                              <ActorLink uri={comment.author} />
                              <span className="muted small">{timeAgo(comment.createdAt)}</span>
                              {actor && (actor.uri === comment.author || actor.isAdmin) ? (
                                <span className="button-row">
                                  <button
                                    type="button"
                                    className="btn btn-small"
                                    onClick={() => {
                                      setEditingCommentId(comment.id)
                                      setEditCommentBody(comment.body)
                                    }}
                                  >{t("Edit")} </button>
                                  <button type="button" className="btn btn-small btn-danger" onClick={() => void deleteComment(snippet.id, comment.id)}>{t("Delete")} </button>
                                </span>
                              ) : null}
                            </div>
                            {editingCommentId === comment.id ? (
                              <form className="inline-form" onSubmit={(event) => void saveCommentEdit(event, snippet.id, comment.id)}>
                                <input value={editCommentBody} onChange={(e) => setEditCommentBody(e.target.value)} required />
                                <button type="submit" className="btn btn-small btn-primary">{t("Save")} </button>
                                <button type="button" className="btn btn-small" onClick={() => setEditingCommentId(null)}>{t("Cancel")} </button>
                              </form>
                            ) : (
                              <p>{comment.body}</p>
                            )}
                          </article>
                        ))}
                      </div>
                    )}
                    {actor ? (
                      <form className="inline-form" onSubmit={(event) => void addComment(event, snippet.id)}>
                        <input value={commentBody} onChange={(e) => setCommentBody(e.target.value)} placeholder={t("Write a comment…")} required />
                        <button type="submit" className="btn btn-small btn-primary">{t("Post comment")} </button>
                      </form>
                    ) : null}
                  </div>
                ) : null}
                {openRevisions === snippet.id ? (
                  <div className="card">
                    <h3>{t("Revision history")}</h3>
                    {revisions.length === 0 ? <p className="muted small">{t("No revisions recorded yet.")}</p> : (
                      <ul className="commit-list">
                        {revisions.map((rev) => (
                          <li key={rev.id}>
                            <strong>{rev.title}</strong> <span className="muted small">{timeAgo(rev.createdAt)}</span>
                            <details>
                              <summary>{t("Show content")}</summary>
                              <pre className="snippet-code"><code>{rev.content}</code></pre>
                            </details>
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                ) : null}
              </article>
            )
          })}
        </div>
      )}
    </div>
  )
}
