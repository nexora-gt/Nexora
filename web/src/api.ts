import { getLocale, t } from './i18n'

let csrfToken = ''

export function setCSRFToken(token: string) {
  csrfToken = token
}

export class ApiError extends Error {
  status: number
  code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

async function request<T>(path: string, options: RequestInit = {}): Promise<T> {
  const method = (options.method || 'GET').toUpperCase()
  const headers = new Headers(options.headers)
  if (method !== 'GET' && method !== 'HEAD') {
    if (csrfToken) {
      headers.set('X-CSRF-Token', csrfToken)
    }
    if (options.body !== undefined && !headers.has('Content-Type') && !(options.body instanceof FormData)) {
      headers.set('Content-Type', 'application/json')
    }
  }

  const response = await fetch(path, {
    credentials: 'include',
    ...options,
    headers,
  })

  if (response.status === 204) {
    return undefined as T
  }

  const text = await response.text()
  let data: unknown = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = text
    }
  }

  if (!response.ok) {
    const maybe = data as { error?: { code?: string; message?: string } } | null
    throw new ApiError(
      response.status,
      maybe?.error?.code || 'request_failed',
      maybe?.error?.message || t('Request failed ({status})', { status: response.status }),
    )
  }

  return data as T
}

export const api = {
  get<T>(path: string): Promise<T> {
    return request<T>(path)
  },
  post<T>(path: string, body?: unknown): Promise<T> {
    return request<T>(path, {
      method: 'POST',
      body: body === undefined ? undefined : JSON.stringify(body),
    })
  },
  patch<T>(path: string, body: unknown): Promise<T> {
    return request<T>(path, {
      method: 'PATCH',
      body: JSON.stringify(body),
    })
  },
  put<T>(path: string, body?: unknown): Promise<T> {
    return request<T>(path, {
      method: 'PUT',
      body: body === undefined ? undefined : JSON.stringify(body),
    })
  },
  upload<T>(path: string, formData: FormData): Promise<T> {
    return request<T>(path, { method: 'POST', body: formData })
  },
  delete<T>(path: string): Promise<T> {
    return request<T>(path, { method: 'DELETE' })
  },
}

const japaneseErrorCodes: Record<string, string> = {
  unauthorized: '認証が必要です。',
  forbidden: 'この操作を行う権限がありません。',
  not_found: 'リソースが見つかりません。',
  rate_limited: 'リクエストが多すぎます。しばらくしてから再試行してください。',
  csrf_failed: 'セッションの検証に失敗しました。ページを再読み込みしてください。',
  invalid_json: 'リクエストの形式が正しくありません。',
  validation_error: '入力内容を確認してください。',
  conflict: 'すでに存在します。',
  confirmation_required: 'この操作には確認が必要です。',
  approval_required: '承認が不足しています。',
  required_checks_pending: '必須チェックが完了していません。',
  required_reviewer_missing: '必須レビュアーの承認が不足しています。',
  branch_protected: '保護されたブランチは変更できません。',
  default_branch: 'デフォルトブランチは削除できません。',
  draft_pr: 'ドラフト PR はマージできません。',
  not_mergeable: 'この PR は現在マージできません。',
  merge_conflict: 'マージコンフリクトがあります。',
  email_taken: 'このメールアドレスはすでに使用されています。',
  username_taken: 'このユーザー名はすでに使用されています。',
  registration_disabled: '新規登録は無効です。',
  invalid_credentials: '認証情報が正しくありません。',
  origin_already_registered: 'このオリジンはすでにリレーに登録されています。既存のインスタンストークンを入力するか、リレー側でインスタンスを削除してください。',
  invalid_registration_token: 'リレーの登録トークンが拒否されました。',
  relay_error: 'リレーがエラーを返しました。',
  relay_unreachable: 'リレーに接続できませんでした。',
  relay_not_configured: 'リレーが設定されていません。',
  relay_token_missing: 'リレーのインスタンストークンが設定されていません。',
  relay_token_invalid: 'リレーがインスタンストークンを拒否しました。',
  instance_disabled: 'このインスタンスはリレー側で無効化されています。',
}

export function errorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    if (getLocale() === 'ja' && japaneseErrorCodes[error.code]) {
      return japaneseErrorCodes[error.code]
    }
    return error.message
  }
  if (error instanceof Error) {
    return error.message
  }
  return t('Something went wrong.')
}
