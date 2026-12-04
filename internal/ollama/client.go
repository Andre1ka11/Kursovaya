// Package ollama adapts the local Ollama HTTP API to the extraction use case.
package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"study-agent/internal/domain"
)

const defaultQueueSize = 4

var ErrBusy = errors.New("Ollama inference queue is full")
var errInvalidChatReply = errors.New("invalid or incomplete Ollama response")

type DeadlineNormalizer interface {
	NormalizeDeadline(context.Context, domain.ExtractionInput, *domain.TaskCandidate) error
}

type Client struct {
	endpoint   string
	model      string
	timeout    time.Duration
	http       *http.Client
	normalizer DeadlineNormalizer
	pending    chan struct{}
	active     chan struct{}
}

func New(baseURL, model string, timeout time.Duration, normalizer DeadlineNormalizer) (*Client, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Scheme != "http" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		(base.Hostname() != "127.0.0.1" && base.Hostname() != "::1") {
		return nil, errors.New("Ollama requires a loopback HTTP address")
	}
	if model == "" || strings.HasSuffix(strings.ToLower(model), "cloud") || timeout <= 0 || normalizer == nil {
		return nil, errors.New("Ollama requires a local model, positive timeout and deadline normalizer")
	}
	return &Client{
		endpoint: base.JoinPath("api", "chat").String(), model: model, timeout: timeout,
		normalizer: normalizer, pending: make(chan struct{}, defaultQueueSize+1), active: make(chan struct{}, 1),
		http: &http.Client{
			Transport:     &http.Transport{IdleConnTimeout: 30 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string         `json:"model"`
	Messages []chatMessage  `json:"messages"`
	Format   any            `json:"format"`
	Options  map[string]any `json:"options"`
	Think    bool           `json:"think"`
	Stream   bool           `json:"stream"`
}

type chatResponse struct {
	Message    chatMessage `json:"message"`
	Done       bool        `json:"done"`
	DoneReason string      `json:"done_reason"`
}

func (c *Client) Extract(ctx context.Context, input domain.ExtractionInput) ([]domain.TaskCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.Text) == "" || utf8.RuneCountInString(input.Text) > 4096 {
		return nil, domain.ErrInvalid
	}
	request := chatRequest{
		Model:    c.model,
		Messages: []chatMessage{{Role: "system", Content: extractionPrompt}, {Role: "user", Content: input.Text}},
		Format:   taskSchema,
		Options:  map[string]any{"temperature": 0, "num_predict": 768},
	}
	response, err := c.infer(ctx, request)
	if err != nil {
		return nil, err
	}
	return c.parseTasks(ctx, input, response.Message.Content)
}

func (c *Client) infer(ctx context.Context, request chatRequest) (chatResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	select {
	case c.pending <- struct{}{}:
		defer func() { <-c.pending }()
	default:
		return chatResponse{}, ErrBusy
	}
	select {
	case c.active <- struct{}{}:
		defer func() { <-c.active }()
	case <-ctx.Done():
		return chatResponse{}, ctx.Err()
	}
	return c.chat(ctx, request)
}

func (c *Client) chat(ctx context.Context, request chatRequest) (chatResponse, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return chatResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(data))
	if err != nil {
		return chatResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return chatResponse{}, fmt.Errorf("Ollama request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return chatResponse{}, fmt.Errorf("Ollama HTTP status %d", resp.StatusCode)
	}
	const maxReply = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return chatResponse{}, fmt.Errorf("read Ollama response: %w", err)
	}
	var result chatResponse
	if len(body) > maxReply || json.Unmarshal(body, &result) != nil || !result.Done || result.DoneReason == "length" {
		return chatResponse{}, errInvalidChatReply
	}
	return result, nil
}
