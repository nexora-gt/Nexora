package identity

import "time"

// Actor is a local user or a cached remote actor.
type Actor struct {
	ID             string     `json:"id"`
	URI            string     `json:"uri"`
	Kind           string     `json:"kind"`
	Username       string     `json:"username"`
	InstanceDomain string     `json:"instanceDomain"`
	DisplayName    string     `json:"displayName"`
	Bio            string     `json:"bio"`
	AvatarURL      string     `json:"avatarUrl"`
	IsAdmin        bool       `json:"isAdmin"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	DeletedAt      *time.Time `json:"deletedAt,omitempty"`
}

func (a Actor) IsLocal() bool {
	return a.Kind == "local"
}

func (a Actor) IsOrganization() bool {
	return a.Kind == "organization"
}

func (a Actor) CanOwnRepositories() bool {
	return a.Kind == "local" || a.Kind == "organization"
}

func (a Actor) Display() string {
	return ActorDisplay(a.Username, a.InstanceDomain)
}

// Key is a public actor key record.
type Key struct {
	ID        string     `json:"id"`
	ActorID   string     `json:"actorId"`
	KeyID     string     `json:"keyId"`
	Algorithm string     `json:"algorithm"`
	PublicKey []byte     `json:"-"`
	CreatedAt time.Time  `json:"createdAt"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}
