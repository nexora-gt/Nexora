export interface Actor {
  id: string
  uri: string
  username: string
  kind?: string
  domain: string
  display: string
  displayName: string
  bio: string
  avatarUrl: string
  isAdmin: boolean
  local: boolean
  createdAt: string
  updatedAt: string
}

export interface InstanceInfo {
  name: string
  domain: string
  origin: string
  version: string
  protocol: string
  registrationEnabled: boolean
  relayUrl?: string
  relayEnabled?: boolean
}

export interface Repository {
  id: string
  uri: string
  ownerActorId: string
  name: string
  description: string
  homepageUrl?: string
  visibility: 'public' | 'private'
  defaultBranch: string
  forkedFrom?: string
  acceptRemoteContributions: boolean
  createdAt: string
  updatedAt: string
  owner: Actor
  cloneUrl: string
  viewerRole?: string
  stars?: number
  topics?: string[]
  viewerStarred?: boolean
  archived?: boolean
}

export interface Label {
  id: string
  name: string
  color: string
  description: string
}

export interface IssueComment {
  id: string
  uri: string
  issueId: string
  author: string
  body: string
  createdAt: string
  updatedAt: string
}

export interface IssueTemplate {
  id: string
  name: string
  title: string
  body: string
  createdAt: string
  updatedAt: string
}

export interface Milestone {
  id: string
  number: number
  title: string
  description: string
  state: 'open' | 'closed'
  dueOn?: string
  createdAt: string
  updatedAt: string
  closedAt?: string
}

export interface Issue {
  id: string
  uri: string
  repositoryId: string
  number: number
  author: string
  title: string
  body: string
  state: 'open' | 'closed'
  createdAt: string
  updatedAt: string
  closedAt?: string
  milestone?: Milestone
  labels: Label[]
  assignees: string[]
  comments?: IssueComment[]
}

export interface PullRequestCommit {
  sha: string
  position: number
  message: string
  authorName: string
  authorEmail: string
  authoredAt: string
}

export interface Review {
  id: string
  uri: string
  pullRequestId: string
  reviewer: string
  state: 'approved' | 'changes_requested' | 'commented'
  body: string
  commitSha: string
  createdAt: string
  dismissedAt?: string
}

export interface PullRequest {
  id: string
  uri: string
  repositoryId: string
  number: number
  author: string
  title: string
  body: string
  state: 'open' | 'closed' | 'merged'
  sourceRepository: string
  sourceRepositoryId?: string
  sourceRef: string
  targetRef: string
  baseSha: string
  headSha: string
  mergedSha?: string
  mergedBy?: string
  mergedAt?: string
  mergeMethod?: string
  draft: boolean
  closedAt?: string
  createdAt: string
  updatedAt: string
  commits: PullRequestCommit[]
  reviews: Review[]
  checks?: CheckStatus[]
  checksState?: string
  comments?: PRComment[]
  autoMerge?: boolean
  autoMergeMethod?: string
  milestone?: Milestone
  labels?: Label[]
  assignees?: string[]
}

export interface Branch {
  name: string
  sha: string
  subject: string
  author: string
  updatedAt: string
}

export interface Tag {
  name: string
  sha: string
  subject: string
  author: string
  updatedAt: string
}

export interface TreeEntry {
  name: string
  path: string
  mode: string
  type: 'blob' | 'tree' | 'commit'
  oid: string
  size: number
}

export interface BlobResponse {
  ref: string
  path: string
  size: number
  binary: boolean
  content?: string
  contentBase64?: string
}

export interface CommitSummary {
  sha: string
  authorName: string
  authorEmail: string
  authorDate: string
  subject: string
}

export interface CommitDetail extends CommitSummary {
  committerName: string
  committerEmail: string
  committerDate: string
  parents: string[] | null
  message: string
}

export interface FileDiff {
  path: string
  added: number
  deleted: number
}

export interface CommitSignature {
  signed: boolean
  verified: boolean
  signer?: string
  keyType?: string
  status: string
  message?: string
}

export interface CommitDetailResponse {
  commit: CommitDetail
  patch: string
  files: FileDiff[]
  signature?: CommitSignature
}

export interface PullDiffResponse {
  baseSha: string
  headSha: string
  files: FileDiff[]
  patch: string
}

export interface Member {
  actor: Actor
  role: string
}

export interface APIToken {
  id: string
  name: string
  prefix: string
  scopes?: string[]
  createdAt: string
  lastUsedAt?: string
  expiresAt?: string
  revokedAt?: string
}

export interface AuthResponse {
  actor: Actor
  csrfToken?: string
  expiresAt?: string
  viaToken?: boolean
  email?: string
  emailVerified?: boolean
}

export interface Notification {
  id: string
  type: string
  actor: string
  repositoryId?: string
  subjectType: string
  subjectId?: string
  subjectUri: string
  title: string
  body: string
  read: boolean
  readAt?: string
  createdAt: string
}

export interface Release {
  id: string
  repositoryId: string
  tagName: string
  name: string
  body: string
  author: string
  draft: boolean
  prerelease: boolean
  createdAt: string
  updatedAt: string
  publishedAt?: string
  assets?: ReleaseAsset[]
}

export interface ReleaseAsset {
  id: string
  releaseId: string
  name: string
  contentType: string
  size: number
  downloadCount: number
  uploadedBy: string
  createdAt: string
}

export interface Webhook {
  id: string
  url: string
  secret?: string
  events: string[]
  active: boolean
  createdBy: string
  createdAt: string
  updatedAt: string
}

export interface WebhookDelivery {
  id: string
  webhookId: string
  event: string
  status: 'pending' | 'delivering' | 'delivered' | 'failed' | 'dead'
  attempts: number
  lastStatusCode?: number
  lastError: string
  nextAttemptAt: string
  createdAt: string
  deliveredAt?: string
  payload?: string
}

export interface SearchIssueItem {
  id: string
  uri: string
  kind: 'issue' | 'pull_request'
  number: number
  title: string
  excerpt: string
  state: string
  author: string
  repositoryId: string
  repositoryName: string
  repositoryOwner: string
  repositoryUri: string
  createdAt: string
  updatedAt: string
}

export interface SearchUserItem {
  id: string
  uri: string
  username: string
  displayName: string
  bio: string
  avatarUrl: string
  domain: string
}

export interface SessionInfo {
  id: string
  createdAt: string
  lastSeenAt: string
  expiresAt: string
  userAgent: string
  ipAddress: string
  current: boolean
}

export interface CheckStatus {
  context: string
  state: 'pending' | 'success' | 'failure' | 'error'
  description: string
  targetUrl: string
  updatedAt: string
}

export interface PRComment {
  id: string
  pullRequestId: string
  author: string
  body: string
  path: string
  line?: number
  side: string
  commitSha: string
  createdAt: string
  updatedAt: string
}

export interface GlobalCodeSearchResult {
  repositoryId: string
  repositoryOwner: string
  repositoryName: string
  repositoryUri: string
  defaultBranch: string
  path: string
  line: number
  text: string
  kind: string
}
