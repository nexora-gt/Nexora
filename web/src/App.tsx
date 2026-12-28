import { t, getLocale, toggleLocale } from './i18n'
import { useEffect, useState } from 'react'
import { Link, NavLink, Outlet, Route, Routes, useLocation, useNavigate } from 'react-router-dom'
import { api } from './api'
import { useAuth } from './auth'
import { Avatar } from './components'
import { AdminPage } from './admin_page'
import { FederationPage } from './federation_page'
import { OrgPage } from './org_pages'
import { SnippetsPage } from './snippets_page'
import { WikiPage } from './wiki_page'
import {
  ExplorePage,
  ForgotPasswordPage,
  HomePage,
  LoginPage,
  NotFoundPage,
  NotificationsPage,
  RegisterPage,
  ResetPasswordPage,
  SearchPage,
  SettingsPage,
  UserProfilePage,
  VerifyEmailPage,
} from './pages'
import {
  CommitPage,
  IssueDetailPage,
  IssuesPage,
  PullDetailPage,
  PullsPage,
  ReleasesPage,
  RepoBlobPage,
  ComparePage,
  RepoLayout,
  RepoOverview,
  RepoSearchPage,
  RepoSettingsPage,
  RepoTreePage,
} from './repo_pages'

function useTheme() {
  const [theme, setTheme] = useState<'light' | 'dark'>(() => {
    const saved = localStorage.getItem('nexora-theme')
    if (saved === 'light' || saved === 'dark') return saved
    return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
  })
  useEffect(() => {
    document.documentElement.dataset.theme = theme
    localStorage.setItem('nexora-theme', theme)
  }, [theme])
  return { theme, toggle: () => setTheme((value) => (value === 'dark' ? 'light' : 'dark')) }
}

function Layout() {
  const { actor, instance, logout } = useAuth()
  const navigate = useNavigate()
  const location = useLocation()
  const { theme, toggle } = useTheme()
  const [unread, setUnread] = useState(0)

  useEffect(() => {
    if (!actor) {
      setUnread(0)
      return
    }
    let active = true
    const load = () => {
      api
        .get<{ unreadCount: number }>('/api/v1/notifications/unread-count')
        .then((data) => {
          if (active) setUnread(data.unreadCount || 0)
        })
        .catch(() => undefined)
    }
    void load()
    const timer = window.setInterval(load, 30000)
    return () => {
      active = false
      window.clearInterval(timer)
    }
  }, [actor, location.pathname])

  async function handleLogout() {
    await logout()
    navigate('/')
  }

  return (
    <div className="app-shell">
      <header className="site-header">
        <div className="container header-inner">
          <div className="brand-group">
            <Link to="/" className="brand" aria-label={t("Nexora home")}>
              <span className="brand-mark" aria-hidden="true">
                N
              </span>
              <span className="brand-name">Nexora</span>
            </Link>
            <span className="instance-badge" title={instance?.origin || window.location.origin}>
              <span className="status-dot" />
              {instance?.domain || window.location.host}
            </span>
          </div>
          <nav className="main-nav" aria-label={t("Main")}>
            <NavLink to="/explore" className={({ isActive }) => (isActive ? 'nav-link active' : 'nav-link')}>{t("Explore")} </NavLink>
            <NavLink to="/search" className={({ isActive }) => (isActive ? 'nav-link active' : 'nav-link')}>{t("Search")} </NavLink>
            <NavLink to="/snippets" className={({ isActive }) => (isActive ? 'nav-link active' : 'nav-link')}>{t("Snippets")} </NavLink>
            {actor ? (
              <>
                <NavLink to="/" end className={({ isActive }) => (isActive ? 'nav-link active' : 'nav-link')}>{t("Dashboard")} </NavLink>
                <NavLink to="/federation" className={({ isActive }) => (isActive ? 'nav-link active' : 'nav-link')}>{t("Federation")} </NavLink>
                {actor.isAdmin ? (
                  <NavLink to="/admin" className={({ isActive }) => (isActive ? 'nav-link active' : 'nav-link')}>{t("Admin")} </NavLink>
                ) : null}
              </>
            ) : null}
          </nav>
          <div className="header-actions">
            <button
              type="button"
              className="btn btn-small"
              onClick={toggleLocale}
              aria-label={t('Switch language')}
              title={t('Switch language')}
            >
              {getLocale() === 'ja' ? 'EN' : '日本語'}
            </button>
            <button type="button" className="icon-btn" onClick={toggle} aria-label={t("Toggle color theme")}>
              {theme === 'dark' ? '☀' : '☾'}
            </button>
            {actor ? (
              <>
                <Link
                  to="/notifications"
                  className="icon-btn bell-btn"
                  aria-label={`Notifications${unread ? ` (${unread} unread)` : ''}`}
                >
                  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
                    <path d="M18 8a6 6 0 0 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9" />
                    <path d="M13.7 21a2 2 0 0 1-3.4 0" />
                  </svg>
                  {unread > 0 ? <span className="notification-badge">{unread > 99 ? '99+' : unread}</span> : null}
                </Link>
                <Link to={`/users/${actor.username}`} className="user-chip">
                  <Avatar name={actor.displayName || actor.username} src={actor.avatarUrl} size="sm" />
                  <span>{actor.displayName || actor.username}</span>
                </Link>
                <Link to="/settings" className="nav-link">{t("Settings")} </Link>
                <button type="button" className="btn btn-small" onClick={handleLogout}>{t("Sign out")} </button>
              </>
            ) : (
              <>
                <Link to="/login" className="nav-link">{t("Sign in")} </Link>
                <Link to="/register" className="btn btn-primary btn-small">{t("Register")} </Link>
              </>
            )}
          </div>
        </div>
      </header>

      <main className="container main-content">
        <Outlet />
      </main>

      <footer className="site-footer">
        <div className="container footer-inner">
          <span>
            Nexora {instance?.version || ''} · NP/1 · <Link to="/explore">{t("Explore")}</Link>
          </span>
          <span className="muted">{t("Federation must not compromise local autonomy.")}</span>
        </div>
      </footer>
    </div>
  )
}

export default function App() {
  return (
    <Routes>
      <Route element={<Layout />}>
        <Route index element={<HomePage />} />
        <Route path="explore" element={<ExplorePage />} />
        <Route path="search" element={<SearchPage />} />
        <Route path="snippets" element={<SnippetsPage />} />
        <Route path="login" element={<LoginPage />} />
        <Route path="forgot-password" element={<ForgotPasswordPage />} />
        <Route path="reset-password" element={<ResetPasswordPage />} />
        <Route path="verify-email" element={<VerifyEmailPage />} />
        <Route path="register" element={<RegisterPage />} />
        <Route path="settings" element={<SettingsPage />} />
        <Route path="notifications" element={<NotificationsPage />} />
        <Route path="federation" element={<FederationPage />} />
        <Route path="admin" element={<AdminPage />} />
        <Route path="users/:username" element={<UserProfilePage />} />
        <Route path="orgs/:slug" element={<OrgPage />} />
        <Route path=":owner/:repo" element={<RepoLayout />}>
          <Route index element={<RepoOverview />} />
          <Route path="tree/*" element={<RepoTreePage />} />
          <Route path="blob/*" element={<RepoBlobPage />} />
          <Route path="search" element={<RepoSearchPage />} />
          <Route path="commit/:sha" element={<CommitPage />} />
          <Route path="compare" element={<ComparePage />} />
          <Route path="issues" element={<IssuesPage />} />
          <Route path="issues/:number" element={<IssueDetailPage />} />
          <Route path="pulls" element={<PullsPage />} />
          <Route path="pulls/:number" element={<PullDetailPage />} />
          <Route path="releases" element={<ReleasesPage />} />
          <Route path="wiki" element={<WikiPage />} />
          <Route path="wiki/:slug" element={<WikiPage />} />
          <Route path="settings" element={<RepoSettingsPage />} />
        </Route>
        <Route path="*" element={<NotFoundPage />} />
      </Route>
    </Routes>
  )
}
