package collector

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/jbmay/token-ledger/internal/protocol"
)

// Client sends usage batches outbound over HTTPS using a write-only bearer token.
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewClient constructs a hardened HTTP client supporting optional custom CA certs.
// TLS verification is NEVER disabled.
func NewClient(cfg Config) (*Client, error) {
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	if cfg.CACertFile != "" {
		pemBytes, err := os.ReadFile(cfg.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read ca_cert_file %s: %w", cfg.CACertFile, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("no valid PEM certificates found in %s", cfg.CACertFile)
		}
		tlsCfg.RootCAs = pool
	}

	transport := &http.Transport{
		TLSClientConfig:     tlsCfg,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        4,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 8 * time.Second,
	}

	return &Client{
		baseURL: cfg.ServerURL,
		apiKey:  cfg.APIKey,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   15 * time.Second,
		},
	}, nil
}

// Ping verifies connectivity and bearer token validity against GET /api/v1/collector/ping.
func (c *Client) Ping(ctx context.Context) (protocol.PingResponse, error) {
	var resp protocol.PingResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/collector/ping", nil)
	if err != nil {
		return resp, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("User-Agent", "token-ledger-collector/1")

	res, err := c.httpClient.Do(req)
	if err != nil {
		return resp, err
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 16<<10))
	if res.StatusCode != http.StatusOK {
		return resp, fmt.Errorf("server returned HTTP %d: %s", res.StatusCode, bytes.TrimSpace(body))
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return resp, err
	}
	return resp, nil
}

// SendBatch uploads a single batch (<= protocol.MaxBatchEvents) with bounded retries
// on transient 5xx / network errors.
func (c *Client) SendBatch(ctx context.Context, events []protocol.UsageEvent) (protocol.BatchResponse, error) {
	var out protocol.BatchResponse
	if len(events) == 0 {
		return out, nil
	}
	payload, err := json.Marshal(protocol.BatchRequest{Events: events})
	if err != nil {
		return out, err
	}

	var lastErr error
	backoffs := []time.Duration{0, 400 * time.Millisecond, 1200 * time.Millisecond}
	for attempt, wait := range backoffs {
		if wait > 0 {
			select {
			case <-ctx.Done():
				return out, ctx.Err()
			case <-time.After(wait):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/usage/batch", bytes.NewReader(payload))
		if err != nil {
			return out, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		req.Header.Set("User-Agent", "token-ledger-collector/1")

		res, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(res.Body, 32<<10))
		_ = res.Body.Close()

		if res.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, &out); err != nil {
				return out, err
			}
			return out, nil
		}
		if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != http.StatusTooManyRequests {
			return out, fmt.Errorf("ingest rejected (HTTP %d): %s", res.StatusCode, bytes.TrimSpace(body))
		}
		lastErr = fmt.Errorf("attempt %d: HTTP %d: %s", attempt+1, res.StatusCode, bytes.TrimSpace(body))
	}
	if lastErr == nil {
		lastErr = errors.New("ingest failed")
	}
	return out, lastErr
}
