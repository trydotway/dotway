package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"
)

type Client struct {
	config Config
	key    []byte
	http   *http.Client
}

func NewClient(c Config) (*Client, error) {
	var err error
	if c, err = normalize(c); err != nil {
		return nil, err
	}
	key, err := loadKey(c.KeyFile)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialEndpoint(ctx, c.Endpoint)
		},
	}
	return &Client{config: c, key: key, http: &http.Client{Transport: tr}}, nil
}

func (c *Client) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return RunResult{}, err
	}
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	n, err := nonce()
	if err != nil {
		return RunResult{}, err
	}
	mac := sign(c.key, ts, n, body)
	timeout := req.TimeoutMS
	if timeout == 0 {
		timeout = 60000
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout+10000)*time.Millisecond)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, "http://dotway.local/v1/run", bytes.NewReader(body))
	if err != nil {
		return RunResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Dotway-Ts", ts)
	httpReq.Header.Set("X-Dotway-Nonce", n)
	httpReq.Header.Set("X-Dotway-Mac", mac)
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return RunResult{}, fmt.Errorf("privileged broker request failed: %w", err)
	}
	defer resp.Body.Close()
	return decodeBrokerResponse(resp)
}

func FormatResult(result RunResult) map[string]any { return formatResult(result) }
