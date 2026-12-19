package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/prentice/p2p-remote-link/core/config"
	"github.com/prentice/p2p-remote-link/core/pairing"
)

// PairWithShortCode redeems a 6-digit short code from the private hub and binds the host.
func (c *ClientEngine) PairWithShortCode(ctx context.Context, code string) (config.ClientConfig, error) {
	norm := pairing.NormalizeShortCode(code)
	if len(norm) != 6 {
		return config.ClientConfig{}, errors.New("请输入 6 位数字短码（例如 839421）")
	}
	uri, err := c.fetchInviteFromHub(ctx, "/api/redeem-code", map[string]string{"code": norm})
	if err != nil {
		return config.ClientConfig{}, err
	}
	return c.PairWithInvite(ctx, uri)
}

// PairWithMasterPassword uses the user's private hub master password to fetch the latest invite and pair in 1 click.
func (c *ClientEngine) PairWithMasterPassword(ctx context.Context, password string) (config.ClientConfig, error) {
	if strings.TrimSpace(password) == "" {
		return config.ClientConfig{}, errors.New("请输入私有门户主密码")
	}
	uri, err := c.fetchInviteFromHub(ctx, "/api/quick-pair", map[string]string{"password": password})
	if err != nil {
		return config.ClientConfig{}, err
	}
	return c.PairWithInvite(ctx, uri)
}

func (c *ClientEngine) fetchInviteFromHub(ctx context.Context, apiPath string, payload map[string]string) (string, error) {
	c.mu.RLock()
	hubURL := c.cfg.HubURL
	c.mu.RUnlock()
	if hubURL == "" {
		hubURL = config.DefaultHubURL
	}

	raw, _ := json.Marshal(payload)
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	endpoint := strings.TrimRight(hubURL, "/") + apiPath
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("连接私有配对门户失败: %w", err)
	}
	defer resp.Body.Close()

	var result struct {
		URI   string `json:"uri"`
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&result)
	if resp.StatusCode != http.StatusOK {
		if result.Error != "" {
			return "", errors.New(result.Error)
		}
		return "", fmt.Errorf("门户返回错误 HTTP %d", resp.StatusCode)
	}
	if result.URI == "" {
		return "", errors.New("门户未返回有效邀请码")
	}
	return result.URI, nil
}
