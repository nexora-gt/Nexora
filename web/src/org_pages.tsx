import { t } from './i18n'
import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { api, errorMessage } from './api'
import { useAuth } from './auth'
import { ErrorBanner, LoadingBlock, PageHeader, RepoCard, SuccessBanner } from './components'
import { CreateRepoForm, type OrgMembership } from './pages'
import type { Actor, Repository } from './types'

interface OrgResponse {
  actor: Actor
  repositories: Repository[]
  viewerRole?: string
}

interface OrgMember {
  actor: Actor
  role: string
}

export function OrgPage() {
  const { slug = '' } = useParams()
  const { actor: viewer } = useAuth()
  const navigate = useNavigate()
  const [org, setOrg] = useState<OrgResponse | null>(null)
  const [members, setMembers] = useState<OrgMember[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [showCreateRepo, setShowCreateRepo] = useState(false)
  const [username, setUsername] = useState('')
  const [role, setRole] = useState('member')
  const [memberError, setMemberError] = useState<string | null>(null)
  const [memberBusy, setMemberBusy] = useState(false)
  const [editingOrg, setEditingOrg] = useState(false)
  const [orgDisplayName, setOrgDisplayName] = useState('')
  const [orgBio, setOrgBio] = useState('')
  const [orgError, setOrgError] = useState<string | null>(null)
  const [orgMessage, setOrgMessage] = useState<string | null>(null)
  const [orgBusy, setOrgBusy] = useState(false)

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const [orgData, memberData] = await Promise.all([
        api.get<OrgResponse>(`/api/v1/orgs/${encodeURIComponent(slug)}`),
        api.get<{ members: OrgMember[] }>(`/api/v1/orgs/${encodeURIComponent(slug)}/members`),
      ])
      setOrg(orgData)
      setMembers(memberData.members || [])
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [slug])

  useEffect(() => {
    void load()
  }, [load])

  const canManage = org?.viewerRole === 'owner' || org?.viewerRole === 'admin'
  const isOwner = org?.viewerRole === 'owner'

  async function saveMember(event: FormEvent, targetUsername: string, targetRole: string) {
    event.preventDefault()
    setMemberBusy(true)
    setMemberError(null)
    try {
      await api.post(`/api/v1/orgs/${encodeURIComponent(slug)}/members`, {
        username: targetUsername,
        role: targetRole,
      })
      await load()
    } catch (err) {
      setMemberError(errorMessage(err))
    } finally {
      setMemberBusy(false)
    }
  }

  async function saveOrg(event: FormEvent) {
    event.preventDefault()
    setOrgBusy(true)
    setOrgError(null)
    setOrgMessage(null)
    try {
      await api.patch(`/api/v1/orgs/${encodeURIComponent(slug)}`, { displayName: orgDisplayName, bio: orgBio })
      setEditingOrg(false)
      setOrgMessage(t("Organization updated."))
      await load()
    } catch (err) {
      setOrgError(errorMessage(err))
    } finally {
      setOrgBusy(false)
    }
  }

  async function deleteOrg() {
    if (!window.confirm(t('Delete organization "{slug}"? It must not own any repositories.', { slug }))) return
    setOrgBusy(true)
    setOrgError(null)
    try {
      await api.delete(`/api/v1/orgs/${encodeURIComponent(slug)}`)
      navigate('/')
    } catch (err) {
      setOrgError(errorMessage(err))
      setOrgBusy(false)
    }
  }

  async function removeMember(memberUsername: string) {
    setMemberBusy(true)
    setMemberError(null)
    try {
      await api.delete(`/api/v1/orgs/${encodeURIComponent(slug)}/members/${encodeURIComponent(memberUsername)}`)
      await load()
    } catch (err) {
      setMemberError(errorMessage(err))
    } finally {
      setMemberBusy(false)
    }
  }

  if (loading) {
    return <LoadingBlock />
  }
  if (!org) {
    return (
      <div>
        <PageHeader title={t("Organization not found")} />
        <ErrorBanner message={error} />
      </div>
    )
  }

  const viewerOrgs: OrgMembership[] = org.viewerRole
    ? [{ organization: org.actor, role: org.viewerRole }]
    : []

  return (
    <div>
      <PageHeader
        title={org.actor.displayName || org.actor.username}
        subtitle={
          <>{t("Organization ·")} <code>{org.actor.uri}</code>
          </>
        }
        actions={
          canManage ? (
            <div className="button-row">
              <button
                type="button"
                className="btn"
                onClick={() => {
                  setOrgDisplayName(org.actor.displayName || '')
                  setOrgBio(org.actor.bio || '')
                  setEditingOrg((v) => !v)
                }}
              >{editingOrg ? t("Cancel") : t("Edit organization")} </button>
              {isOwner ? (
                <button type="button" className="btn btn-danger" onClick={() => void deleteOrg()} disabled={orgBusy}>{t("Delete organization")} </button>
              ) : null}
              <button type="button" className="btn btn-primary" onClick={() => setShowCreateRepo((v) => !v)}>
                {showCreateRepo ? t("Close") : t("New repository")}
              </button>
            </div>
          ) : null
        }
      />
      <ErrorBanner message={orgError} />
      <SuccessBanner message={orgMessage} />
      {editingOrg && canManage ? (
        <form className="card form-card" onSubmit={saveOrg}>
          <label>
            <span>{t("Display name")}</span>
            <input value={orgDisplayName} onChange={(e) => setOrgDisplayName(e.target.value)} maxLength={100} />
          </label>
          <label>
            <span>{t("Bio")}</span>
            <textarea value={orgBio} onChange={(e) => setOrgBio(e.target.value)} rows={3} maxLength={1000} />
          </label>
          <div className="form-actions">
            <button type="submit" className="btn btn-primary" disabled={orgBusy}>{orgBusy ? t("Saving…") : t("Save organization")} </button>
          </div>
        </form>
      ) : null}
      {org.actor.bio ? <p className="muted">{org.actor.bio}</p> : null}

      {showCreateRepo && viewer && canManage ? (
        <CreateRepoForm
          owner={org.actor}
          orgs={viewerOrgs}
          onCreated={(repo) => {
            setShowCreateRepo(false)
            navigate(`/${repo.owner.username}/${repo.name}`)
          }}
          onCancel={() => setShowCreateRepo(false)}
        />
      ) : null}

      <ErrorBanner message={error} />

      <section className="section">
        <h2>{t("Repositories")}</h2>
        {org.repositories.length === 0 ? (
          <p className="muted">{t("No public repositories in this organization yet.")}</p>
        ) : (
          <div className="repo-grid">
            {org.repositories.map((repo) => (
              <RepoCard key={repo.id} repo={repo} />
            ))}
          </div>
        )}
      </section>

      <section className="section">
        <h2>{t("Members")}</h2>
        <ErrorBanner message={memberError} />
        <div className="card">
          {members.map((member) => (
            <div key={member.actor.id} className="list-row" style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
              <Link to={`/users/${member.actor.username}`} className="list-title">
                {member.actor.displayName || member.actor.username}
              </Link>
              <span className="muted">@{member.actor.username}</span>
              <span className="badge">{t(member.role)}</span>
              {canManage && (member.role !== 'owner' || isOwner) ? (
                <>
                  {member.role !== 'owner' || isOwner ? (
                    <select
                      aria-label={`Role for ${member.actor.username}`}
                      value={member.role}
                      disabled={memberBusy}
                      onChange={(e) => {
                        const nextRole = e.target.value
                        setMembers((current) =>
                          current.map((m) => (m.actor.id === member.actor.id ? { ...m, role: nextRole } : m)),
                        )
                        void api
                          .post(`/api/v1/orgs/${encodeURIComponent(slug)}/members`, {
                            username: member.actor.username,
                            role: nextRole,
                          })
                          .then(() => load())
                          .catch((err) => setMemberError(errorMessage(err)))
                      }}
                    >
                      <option value="member">{t("member")}</option>
                      <option value="admin">{t("admin")}</option>
                      {isOwner ? <option value="owner">{t("owner")}</option> : null}
                    </select>
                  ) : null}
                  <button
                    type="button"
                    className="btn btn-small"
                    disabled={memberBusy}
                    onClick={() => void removeMember(member.actor.username)}
                  >{t("Remove")} </button>
                </>
              ) : null}
            </div>
          ))}
        </div>
        {canManage ? (
          <form
            className="card form-card"
            onSubmit={(event) => {
              void saveMember(event, username, role).then(() => setUsername(''))
            }}
          >
            <h3>{t("Add or update member")}</h3>
            <div className="form-grid">
              <label>
                <span>{t("Username")}</span>
                <input value={username} onChange={(e) => setUsername(e.target.value)} required />
              </label>
              <label>
                <span>{t("Role")}</span>
                <select value={role} onChange={(e) => setRole(e.target.value)}>
                  <option value="member">{t("member — read repositories")}</option>
                  <option value="admin">{t("admin — manage repositories and members")}</option>
                  {isOwner ? <option value="owner">{t("owner — full control")}</option> : null}
                </select>
              </label>
            </div>
            <div className="form-actions">
              <button type="submit" className="btn btn-primary" disabled={memberBusy}>{t("Save member")} </button>
            </div>
          </form>
        ) : null}
      </section>
    </div>
  )
}
