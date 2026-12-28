package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// codexClientID is the public OAuth client of the Codex CLI, the same one
	// oh-my-pi uses: the ChatGPT account endpoint accepts it without a secret.
	codexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
	// codexAuthBase is the OAuth origin of the ChatGPT account service.
	codexAuthBase = "https://auth.openai.com"
	// codexOriginator identifies ksh to the Codex backend, the way oh-my-pi
	// sends "omp".
	codexOriginator = "ksh"
	// codexDefaultBaseURL is the ChatGPT backend the OAuth token authenticates.
	codexDefaultBaseURL = "https://chatgpt.com/backend-api"
	// codexTokenTimeout bounds one token endpoint call.
	codexTokenTimeout = 15 * time.Second
	// codexDevicePollInterval is the device-code poll cadence: the server
	// interval plus a safety margin, capped like oh-my-pi.
	codexDevicePollInterval = 5 * time.Second
	// codexDeviceMaxPolls bounds the device-code wait.
	codexDeviceMaxPolls = 120
	// codexRefreshSkew refreshes a token this long before it expires, so a
	// request never starts with a token that dies mid-flight.
	codexRefreshSkew = 60 * time.Second
)

// CodexAuth is one stored ChatGPT OAuth grant. The access token authorizes
// /responses and /wham/usage; the refresh token mints a new pair.
type CodexAuth struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token,omitempty"`
	ExpiresAt    int64  `json:"expires_at"` // unix seconds
	AccountID    string `json:"account_id,omitempty"`
	Email        string `json:"email,omitempty"`
	PlanType     string `json:"plan_type,omitempty"`
}

// defaultCodexAuthPath is where the OAuth grant lives: one install-wide file,
// never a project file, so every project shares one ChatGPT login.
func defaultCodexAuthPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ksh", "codex-auth.json")
}

// loadCodexAuth reads a stored grant, nil when none is stored yet.
func loadCodexAuth(path string) (*CodexAuth, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading Codex auth %s: %w", path, err)
	}
	var auth CodexAuth
	if err := json.Unmarshal(data, &auth); err != nil {
		return nil, fmt.Errorf("decoding Codex auth %s: %w", path, err)
	}
	if auth.AccessToken == "" || auth.RefreshToken == "" {
		return nil, fmt.Errorf("Codex auth %s has no token pair; run ksh codex-login", path)
	}
	return &auth, nil
}

// saveCodexAuth writes a grant atomically with owner-only permissions: the
// refresh token is a credential, so the file never leaves 0600.
func saveCodexAuth(path string, auth *CodexAuth) error {
	if path == "" {
		return errors.New("no home directory for the Codex auth file")
	}
	data, err := json.Marshal(auth)
	if err != nil {
		return fmt.Errorf("encoding Codex auth: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating Codex auth directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".codex-auth-*.tmp")
	if err != nil {
		return fmt.Errorf("creating Codex auth temp file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("writing Codex auth: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("setting Codex auth permissions: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("closing Codex auth temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replacing Codex auth: %w", err)
	}
	return nil
}

// LoginCodex runs the device-code flow against the real ChatGPT endpoint and
// stores the grant. onCode is called once with the user code and the URL to
// open; the caller prints them and the flow polls until the user signs in.
func LoginCodex(ctx context.Context, onCode func(code, url string)) (*CodexAuth, error) {
	auth, err := loginCodexDevice(ctx, http.DefaultClient, codexAuthBase, onCode)
	if err != nil {
		return nil, err
	}
	if err := saveCodexAuth(defaultCodexAuthPath(), auth); err != nil {
		return nil, err
	}
	return auth, nil
}

// loginCodexDevice is the headless flow: request a user code, show it, poll
// the token endpoint until the browser sign-in completes, then exchange.
func loginCodexDevice(ctx context.Context, client *http.Client, authBase string, onCode func(code, url string)) (*CodexAuth, error) {
	initBody, err := json.Marshal(map[string]string{"client_id": codexClientID})
	if err != nil {
		return nil, fmt.Errorf("encoding device code request: %w", err)
	}
	var initData struct {
		DeviceAuthID string `json:"device_auth_id"`
		UserCode     string `json:"user_code"`
		Interval     any    `json:"interval"`
	}
	if err := codexPostJSON(ctx, client, authBase+"/api/accounts/deviceauth/usercode", initBody, &initData); err != nil {
		return nil, fmt.Errorf("starting device authorization: %w", err)
	}
	if initData.DeviceAuthID == "" || initData.UserCode == "" {
		return nil, errors.New("device authorization response has no device_auth_id or user_code")
	}
	interval := codexDevicePollInterval
	if secs, ok := codexIntervalSeconds(initData.Interval); ok && secs > 0 {
		interval = time.Duration(secs)*time.Second + 3*time.Second
	}
	if onCode != nil {
		onCode(initData.UserCode, authBase+"/codex/device")
	}
	pollBody, err := json.Marshal(map[string]string{
		"device_auth_id": initData.DeviceAuthID,
		"user_code":      initData.UserCode,
	})
	if err != nil {
		return nil, fmt.Errorf("encoding device poll: %w", err)
	}
	for poll := 0; poll < codexDeviceMaxPolls; poll++ {
		wait := interval
		if poll == 0 && wait > codexDevicePollInterval {
			wait = codexDevicePollInterval
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		var pollData struct {
			AuthorizationCode string `json:"authorization_code"`
			CodeVerifier      string `json:"code_verifier"`
		}
		pending, err := codexPostJSONPending(ctx, client, authBase+"/api/accounts/deviceauth/token", pollBody, &pollData)
		if err != nil {
			return nil, fmt.Errorf("polling device token: %w", err)
		}
		if pending {
			continue
		}
		if pollData.AuthorizationCode == "" || pollData.CodeVerifier == "" {
			return nil, errors.New("device token response has no authorization_code or code_verifier")
		}
		return exchangeCodexCode(ctx, client, authBase, pollData.AuthorizationCode, pollData.CodeVerifier, authBase+"/deviceauth/callback")
	}
	return nil, errors.New("device authorization timed out: the sign-in was not completed")
}

// exchangeCodexCode swaps an authorization code for a token pair.
func exchangeCodexCode(ctx context.Context, client *http.Client, authBase, code, verifier, redirectURI string) (*CodexAuth, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {codexClientID},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
	}
	return codexTokenGrant(ctx, client, authBase, form)
}

// refreshCodexToken mints a new pair from the stored refresh token. The
// server may rotate the refresh token; when it sends none, the old one stays.
func refreshCodexToken(ctx context.Context, client *http.Client, auth *CodexAuth) (*CodexAuth, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {codexClientID},
		"refresh_token": {auth.RefreshToken},
	}
	next, err := codexTokenGrant(ctx, client, codexAuthBase, form)
	if err != nil {
		return nil, err
	}
	if next.RefreshToken == "" {
		next.RefreshToken = auth.RefreshToken
	}
	if next.AccountID == "" {
		next.AccountID = auth.AccountID
	}
	if next.Email == "" {
		next.Email = auth.Email
	}
	if next.PlanType == "" {
		next.PlanType = auth.PlanType
	}
	return next, nil
}

// codexTokenGrant posts one form grant and decodes the token response.
func codexTokenGrant(ctx context.Context, client *http.Client, authBase string, form url.Values) (*CodexAuth, error) {
	ctx, cancel := context.WithTimeout(ctx, codexTokenTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, authBase+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("building token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling token endpoint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("reading token answer: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("token endpoint returned %d: %s", resp.StatusCode, previewBody(body))
	}
	var data struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("decoding token answer: %w", err)
	}
	if data.AccessToken == "" || data.ExpiresIn <= 0 {
		return nil, errors.New("token response has no access_token or expires_in")
	}
	auth := &CodexAuth{
		AccessToken:  data.AccessToken,
		RefreshToken: data.RefreshToken,
		IDToken:      data.IDToken,
		ExpiresAt:    time.Now().Add(time.Duration(data.ExpiresIn) * time.Second).Unix(),
	}
	if claims := decodeCodexJWT(data.AccessToken); claims != nil {
		auth.AccountID = claims.AccountID
	}
	if claims := decodeCodexJWT(data.IDToken); claims != nil {
		if auth.AccountID == "" {
			auth.AccountID = claims.AccountID
		}
		auth.Email = claims.Email
		auth.PlanType = claims.PlanType
	}
	return auth, nil
}

// codexPostJSON posts a JSON body and decodes a 2xx answer into out.
func codexPostJSON(ctx context.Context, client *http.Client, url string, body []byte, out any) error {
	pending, err := codexPostJSONPending(ctx, client, url, body, out)
	if err != nil {
		return err
	}
	if pending {
		return errors.New("unexpected pending answer")
	}
	return nil
}

// codexPostJSONPending is codexPostJSON reporting the 403/404 "not signed in
// yet" of the device poll as pending instead of an error.
func codexPostJSONPending(ctx context.Context, client *http.Client, url string, body []byte, out any) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, codexTokenTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(body)))
	if err != nil {
		return false, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Errorf("calling %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return true, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return false, fmt.Errorf("reading answer: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Errorf("%s returned %d: %s", url, resp.StatusCode, previewBody(data))
	}
	if err := json.Unmarshal(data, out); err != nil {
		return false, fmt.Errorf("decoding answer: %w", err)
	}
	return false, nil
}

func codexIntervalSeconds(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), n > 0
	case string:
		var secs int
		if _, err := fmt.Sscanf(n, "%d", &secs); err == nil {
			return secs, true
		}
	}
	return 0, false
}

// resolveCodexToken returns the bearer to send for one request: the model's
// own API key verbatim when set, else the stored OAuth grant, refreshed when
// it is inside the skew window. A refreshed grant is saved before the request
// goes out, so a crash after the refresh does not lose the new pair.
func resolveCodexToken(ctx context.Context, model Model, client *http.Client, authPath string) (string, string, error) {
	if model.APIKey != "" {
		return model.APIKey, codexAccountID(model.APIKey), nil
	}
	auth, err := loadCodexAuth(authPath)
	if err != nil {
		return "", "", err
	}
	if auth == nil {
		return "", "", errors.New("no ChatGPT login: run ksh codex-login, or set apiKey to an OpenAI API key")
	}
	if time.Until(time.Unix(auth.ExpiresAt, 0)) > codexRefreshSkew {
		return auth.AccessToken, auth.AccountID, nil
	}
	next, err := refreshCodexToken(ctx, client, auth)
	if err != nil {
		return "", "", fmt.Errorf("refreshing Codex token: %w", err)
	}
	if err := saveCodexAuth(authPath, next); err != nil {
		return "", "", fmt.Errorf("saving refreshed Codex token: %w", err)
	}
	return next.AccessToken, next.AccountID, nil
}

// codexClaims is the identity slice of a Codex JWT: the ChatGPT account the
// token draws limits from, plus email and plan from the id token.
type codexClaims struct {
	AccountID string
	Email     string
	PlanType  string
}

// decodeCodexJWT reads the claims without verifying the signature: the token
// came from the token endpoint over TLS, and the claim only picks the account
// header and the display name.
func decodeCodexJWT(token string) *codexClaims {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var raw struct {
		Auth struct {
			AccountID string `json:"chatgpt_account_id"`
			PlanType  string `json:"chatgpt_plan_type"`
		} `json:"https://api.openai.com/auth"`
		Profile struct {
			Email string `json:"email"`
		} `json:"https://api.openai.com/profile"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil
	}
	return &codexClaims{
		AccountID: raw.Auth.AccountID,
		Email:     strings.ToLower(strings.TrimSpace(raw.Profile.Email)),
		PlanType:  strings.ToLower(strings.TrimSpace(raw.Auth.PlanType)),
	}
}

func codexAccountID(token string) string {
	if claims := decodeCodexJWT(token); claims != nil {
		return claims.AccountID
	}
	return ""
}
