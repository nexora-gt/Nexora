package identity

import (
	"net/url"
	"strings"
)

// NormalizeOrigin returns scheme://host without a trailing slash.
func NormalizeOrigin(origin string) string {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return origin
	}
	return u.Scheme + "://" + u.Host
}

func ActorURI(origin, username string) string {
	return NormalizeOrigin(origin) + "/users/" + url.PathEscape(username)
}

func OrganizationURI(origin, slug string) string {
	return NormalizeOrigin(origin) + "/orgs/" + url.PathEscape(slug)
}

func ActorDisplay(username, domain string) string {
	return username + "@" + domain
}

func RepositoryURI(origin, owner, name string) string {
	return NormalizeOrigin(origin) + "/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func RepositoryCloneURL(origin, owner, name string) string {
	return RepositoryURI(origin, owner, name) + ".git"
}

func IssueURI(origin, owner, repo string, number int) string {
	return RepositoryURI(origin, owner, repo) + "/issues/" + itoa(number)
}

func PullRequestURI(origin, owner, repo string, number int) string {
	return RepositoryURI(origin, owner, repo) + "/pulls/" + itoa(number)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	negative := n < 0
	if negative {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if negative {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
