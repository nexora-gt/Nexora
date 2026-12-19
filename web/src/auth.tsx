import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { api, ApiError, setCSRFToken } from './api'
import { getPasskeyAssertion } from './passkey'
import type { Actor, AuthResponse, InstanceInfo } from './types'

interface AuthContextValue {
  actor: Actor | null
  instance: InstanceInfo | null
  loading: boolean
  login: (username: string, password: string, code?: string) => Promise<void>
  loginWithPasskey: (username: string) => Promise<void>
  register: (username: string, password: string, email?: string) => Promise<void>
  logout: () => Promise<void>
  refresh: () => Promise<void>
  updateActor: (actor: Actor) => void
}

const AuthContext = createContext<AuthContextValue | undefined>(undefined)

export function AuthProvider({ children }: { children: ReactNode }) {
  const [actor, setActor] = useState<Actor | null>(null)
  const [instance, setInstance] = useState<InstanceInfo | null>(null)
  const [loading, setLoading] = useState(true)

  const refresh = useCallback(async () => {
    try {
      const me = await api.get<AuthResponse>('/api/v1/auth/me')
      setActor(me.actor)
      setCSRFToken(me.csrfToken || '')
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) {
        setActor(null)
        setCSRFToken('')
      } else {
        console.error(error)
      }
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void refresh()
    api
      .get<InstanceInfo>('/api/v1/instance')
      .then(setInstance)
      .catch((error) => console.error(error))
  }, [refresh])

  const login = useCallback(async (username: string, password: string, code?: string) => {
    const response = await api.post<AuthResponse>('/api/v1/auth/login', { username, password, code: code || '' })
    setActor(response.actor)
    setCSRFToken(response.csrfToken || '')
  }, [])

  const loginWithPasskey = useCallback(async (username: string) => {
    const options = await api.post<Record<string, unknown>>('/api/v1/auth/passkey/options', { username })
    const assertion = await getPasskeyAssertion(options, username)
    const response = await api.post<AuthResponse>('/api/v1/auth/passkey/login', assertion)
    setActor(response.actor)
    setCSRFToken(response.csrfToken || '')
  }, [])

  const register = useCallback(async (username: string, password: string, email?: string) => {
    const response = await api.post<AuthResponse>('/api/v1/auth/register', { username, password, email: email || '' })
    setActor(response.actor)
    setCSRFToken(response.csrfToken || '')
  }, [])

  const logout = useCallback(async () => {
    try {
      await api.post('/api/v1/auth/logout')
    } finally {
      setActor(null)
      setCSRFToken('')
    }
  }, [])

  const updateActor = useCallback((next: Actor) => setActor(next), [])

  const value = useMemo<AuthContextValue>(
    () => ({ actor, instance, loading, login, loginWithPasskey, register, logout, refresh, updateActor }),
    [actor, instance, loading, login, loginWithPasskey, register, logout, refresh, updateActor],
  )

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}

export function useAuth(): AuthContextValue {
  const value = useContext(AuthContext)
  if (!value) {
    throw new Error('useAuth must be used inside AuthProvider')
  }
  return value
}
