package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"time"
)

type deliveryJob struct {
	ID        string
	WebhookID string
	URL       string
	Secret    string
	Event     string
	Payload   []byte
	Attempts  int
}

func (s *Service) Start(parent context.Context) {
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runWorker(ctx)
	}()
}

func (s *Service) Close() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		s.wg.Wait()
	}
}

func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) runWorker(ctx context.Context) {
	ticker := time.NewTicker(workerPollInterval)
	defer ticker.Stop()
	for {
		s.deliverDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
		}
	}
}

func (s *Service) deliverDue(ctx context.Context) {
	jobs, err := s.claimDeliveries(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.Error("webhook claim failed", "error", err)
		}
		return
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		s.deliverJob(ctx, job)
	}
}

func (s *Service) claimDeliveries(ctx context.Context) ([]deliveryJob, error) {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		WITH due AS (
			SELECT id FROM webhook_deliveries
			WHERE status IN ('pending', 'failed') AND next_attempt_at <= now()
			ORDER BY next_attempt_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE webhook_deliveries d
		SET status = 'delivering', updated_at = now()
		FROM due, webhooks w
		WHERE d.id = due.id AND w.id = d.webhook_id
		RETURNING d.id::text, w.id::text, w.url, w.secret, d.event, d.payload, d.attempts`, deliveryBatchSize)
	if err != nil {
		return nil, err
	}
	var jobs []deliveryJob
	for rows.Next() {
		var job deliveryJob
		if err := rows.Scan(&job.ID, &job.WebhookID, &job.URL, &job.Secret, &job.Event, &job.Payload, &job.Attempts); err != nil {
			rows.Close()
			return nil, err
		}
		jobs = append(jobs, job)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return jobs, nil
}

func signPayload(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (s *Service) deliverJob(ctx context.Context, job deliveryJob) {
	statusCode := 0
	var deliveryErr error
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	secret, secretErr := s.openSecret(job.Secret)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, job.URL, bytes.NewReader(job.Payload))
	if secretErr != nil {
		deliveryErr = secretErr
	} else if err != nil {
		deliveryErr = err
	} else {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "nexora-webhook/0.1.0")
		req.Header.Set("X-Nexora-Event", job.Event)
		req.Header.Set("X-Nexora-Delivery", job.ID)
		req.Header.Set("X-Nexora-Signature", signPayload(secret, job.Payload))
		resp, doErr := s.client.Do(req)
		if doErr != nil {
			deliveryErr = doErr
		} else {
			statusCode = resp.StatusCode
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if statusCode < 200 || statusCode >= 300 {
				deliveryErr = fmt.Errorf("webhook endpoint returned %d", statusCode)
			}
		}
	}

	if deliveryErr == nil {
		_, _ = s.db.Pool.Exec(ctx, `
			UPDATE webhook_deliveries
			SET status = 'delivered', attempts = attempts + 1, last_status_code = $2,
			    last_error = '', delivered_at = now(), updated_at = now()
			WHERE id = $1`, job.ID, statusCode)
		return
	}

	attempts := job.Attempts + 1
	status := "failed"
	nextAttempt := time.Now().UTC().Add(backoffDuration(attempts))
	if (statusCode >= 400 && statusCode < 500 && statusCode != http.StatusTooManyRequests && statusCode != http.StatusRequestTimeout) ||
		attempts >= maxAttempts {
		status = "dead"
	}
	errText := deliveryErr.Error()
	if len(errText) > 1000 {
		errText = errText[:1000]
	}
	var code any
	if statusCode > 0 {
		code = statusCode
	}
	_, _ = s.db.Pool.Exec(ctx, `
		UPDATE webhook_deliveries
		SET status = $2, attempts = $3, next_attempt_at = $4,
		    last_status_code = $5, last_error = $6, updated_at = now()
		WHERE id = $1`, job.ID, status, attempts, nextAttempt, code, errText)
}

func backoffDuration(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 6 {
		attempts = 6
	}
	return time.Duration(1<<attempts) * time.Second
}
