package notification

import (
	"context"
	"net"
	"net/smtp"
	"strconv"
	"strings"
)

func (s *Service) sendNotificationEmails(ctx context.Context, items []Notification) {
	if !s.cfg.EmailNotificationsEnabled || strings.TrimSpace(s.cfg.SMTPHost) == "" || len(items) == 0 {
		return
	}
	host := strings.TrimSpace(s.cfg.SMTPHost)
	port := s.cfg.SMTPPort
	if port <= 0 {
		port = 587
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var auth smtp.Auth
	if s.cfg.SMTPUsername != "" {
		auth = smtp.PlainAuth("", s.cfg.SMTPUsername, s.cfg.SMTPPassword, host)
	}
	go func() {
		for _, item := range items {
			var email string
			if err := s.db.Pool.QueryRow(context.Background(), `SELECT COALESCE(email, '') FROM users WHERE actor_id = $1`, item.ActorID).Scan(&email); err != nil || strings.TrimSpace(email) == "" {
				continue
			}
			var emailEnabled bool
			if err := s.db.Pool.QueryRow(context.Background(), `
				SELECT COALESCE((SELECT enabled FROM notification_preferences
					WHERE actor_id = $1 AND category = 'email'), true)`, item.ActorID).Scan(&emailEnabled); err == nil && !emailEnabled {
				continue
			}
			subject := "[Nexora] " + item.Title
			body := "You have a new notification on Nexora.\n\n" +
				item.Title + "\n" +
				item.Body + "\n\n" +
				s.cfg.ExternalURL
			message := "From: " + s.cfg.SMTPFrom + "\r\n" +
				"To: " + email + "\r\n" +
				"Subject: " + subject + "\r\n" +
				"MIME-Version: 1.0\r\n" +
				"Content-Type: text/plain; charset=utf-8\r\n" +
				"\r\n" + body
			if err := smtp.SendMail(addr, auth, s.cfg.SMTPFrom, []string{email}, []byte(message)); err != nil {
				s.logger.Warn("send notification email failed", "actor", item.ActorID, "error", err)
			}
		}
	}()
}
