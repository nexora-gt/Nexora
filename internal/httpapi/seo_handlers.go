package httpapi

import (
	"fmt"
	"net/http"
	"strings"
)

func (s *Server) handleRobots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintf(w, "User-agent: *\nAllow: /\nDisallow: /api/\nDisallow: /admin\nDisallow: /settings\nDisallow: /federation\nSitemap: %s/sitemap.xml\n", s.cfg.ExternalOrigin())
}

func (s *Server) handleSitemap(w http.ResponseWriter, r *http.Request) {
	origin := s.cfg.ExternalOrigin()
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT a.username, r.name, r.updated_at
		FROM repositories r
		JOIN actors a ON a.id = r.owner_actor_id
		WHERE r.deleted_at IS NULL AND r.visibility = 'public'
		ORDER BY r.updated_at DESC
		LIMIT 5000`)
	if err != nil {
		s.writeInternalError(w, "sitemap", err)
		return
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n")
	add := func(loc, lastmod string) {
		b.WriteString("  <url><loc>")
		b.WriteString(xmlEscape(loc))
		b.WriteString("</loc>")
		if lastmod != "" {
			b.WriteString("<lastmod>")
			b.WriteString(xmlEscape(lastmod))
			b.WriteString("</lastmod>")
		}
		b.WriteString("</url>\n")
	}
	add(origin+"/", "")
	add(origin+"/explore", "")
	for rows.Next() {
		var owner, name, updated string
		if err := rows.Scan(&owner, &name, &updated); err != nil {
			s.writeInternalError(w, "scan sitemap", err)
			return
		}
		add(origin+"/"+owner+"/"+name, updated)
	}
	b.WriteString("</urlset>\n")
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

func xmlEscape(value string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return replacer.Replace(value)
}
