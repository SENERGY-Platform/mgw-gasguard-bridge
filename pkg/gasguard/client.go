/*
 * Copyright 2026 InfAI (CC SES)
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *    http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package gasguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	maxSettingsBody = 4 << 20
	maxShortBody    = 4 << 10
)

// Settings holds the fields of /load_einstellungen the bridge uses.
type Settings struct {
	// Reading is the meter reading in m³ as the device wrote it.
	Reading json.Number
	// PulseVolume is m³ per pulse (cms), nil if the device did not send it.
	PulseVolume *big.Rat
}

// ReadingRat returns Reading as an exact rational.
func (s Settings) ReadingRat() *big.Rat {
	r, _ := ParseDecimal(string(s.Reading))
	return r
}

type Client struct {
	base string
	http *http.Client
}

func NewClient(address string, timeout time.Duration) *Client {
	jar, _ := cookiejar.New(nil)
	return &Client{
		base: "http://" + address,
		http: &http.Client{
			Timeout: timeout,
			Jar:     jar,
			Transport: &http.Transport{
				// No proxy for a device in the local network. A fresh connection per request means
				// the transport never replays a request on a reused connection that broke.
				Proxy:             nil,
				DialContext:       (&net.Dialer{Timeout: timeout}).DialContext,
				DisableKeepAlives: true,
			},
			// A redirect would make the client send the POST a second time.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c *Client) LoadSettings(ctx context.Context) (Settings, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/load_einstellungen", nil)
	if err != nil {
		return Settings{}, err
	}
	status, body, err := c.do(req, maxSettingsBody)
	if err != nil {
		return Settings{}, err
	}
	if status != http.StatusOK {
		return Settings{}, fmt.Errorf("load_einstellungen: status %d", status)
	}
	return parseSettings(body)
}

func parseSettings(body []byte) (Settings, error) {
	var raw struct {
		Zs  *json.Number    `json:"zs"`
		Cms json.RawMessage `json:"cms"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Settings{}, fmt.Errorf("load_einstellungen: %w", err)
	}
	if raw.Zs == nil {
		return Settings{}, errors.New("load_einstellungen: field zs missing")
	}
	if _, ok := ParseDecimal(string(*raw.Zs)); !ok {
		return Settings{}, fmt.Errorf("load_einstellungen: zs %q is not a usable number", truncate(string(*raw.Zs), 64))
	}
	s := Settings{Reading: *raw.Zs}
	// cms only feeds the divisor in the correction event, so an unusable value is dropped instead of failing the command.
	var cms json.Number
	if len(raw.Cms) > 0 && json.Unmarshal(raw.Cms, &cms) == nil {
		if r, ok := ParseDecimal(string(cms)); ok {
			s.PulseVolume = r
		}
	}
	return s, nil
}

// decimalPattern is the JSON number grammar with at most three exponent digits, so big.Rat never has to build a huge power of ten.
var decimalPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]{1,3})?$`)

// ParseDecimal parses a JSON number exactly.
func ParseDecimal(s string) (*big.Rat, bool) {
	if len(s) > 64 || !decimalPattern.MatchString(s) {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}

// CheckPassword sends the password as raw body, like the device's own page does.
func (c *Client) CheckPassword(ctx context.Context, password string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/check_pw", strings.NewReader(password))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	status, body, err := c.do(req, maxShortBody)
	if err != nil {
		return err
	}
	if status != http.StatusOK || strings.TrimSpace(string(body)) != "OK" {
		return fmt.Errorf("check_pw rejected: status %d", status)
	}
	return nil
}

// SetReading posts the new reading once. It must never be retried, a late duplicate would erase gas counted in between.
func (c *Client) SetReading(ctx context.Context, value string) error {
	form := url.Values{"zaehlerstand": {value}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/zaehlerstand_setzen", strings.NewReader(form))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, body, err := c.do(req, maxShortBody)
	if err != nil {
		return err
	}
	if status != http.StatusOK || strings.TrimSpace(string(body)) != "OK" {
		return fmt.Errorf("zaehlerstand_setzen: status %d, body %q", status, truncate(string(body), 64))
	}
	return nil
}

func (c *Client) do(req *http.Request, limit int64) (status int, body []byte, err error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if int64(len(body)) > limit {
		return resp.StatusCode, nil, fmt.Errorf("%s: response larger than %d bytes", req.URL.Path, limit)
	}
	return resp.StatusCode, body, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
