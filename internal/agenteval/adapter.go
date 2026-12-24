package agenteval

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const adapterProtocol = 1

type adapterInfo struct {
	Protocol    int               `json:"protocol"`
	Role        string            `json:"role"`
	ProviderEnv map[string]string `json:"provider_env"`
	Digest      string            `json:"sha256"`
	Revision    string            `json:"revision"`
}

// A run gets its default role, provider names and revision from the exact
// Jigsmith build under test, including when the client runs outside a checkout.
func (o *Options) prepare(ctx context.Context) error {
	if o.info != nil {
		return nil
	}
	if o.Adapter == "" {
		o.Adapter = DefaultAdapter()
	}
	bin, err := exec.LookPath(o.Adapter)
	if err != nil {
		return fmt.Errorf("cannot find %q: build cmd/jigsmith-eval-adapter in Jigsmith and pass -adapter: %w", o.Adapter, err)
	}
	o.Adapter, err = filepath.Abs(bin)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := adapterCommand(ctx, o.Adapter, "describe")
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("describe Jigsmith adapter: %w", err)
	}
	var info adapterInfo
	if err := json.Unmarshal(data, &info); err != nil || info.Protocol != adapterProtocol || info.Role == "" || len(info.ProviderEnv) == 0 {
		return fmt.Errorf("invalid Jigsmith adapter description (expected protocol %d)", adapterProtocol)
	}
	// Even a local uncommitted build or a binary without VCS metadata
	// must invalidate a checkpoint made with a different adapter.
	f, err := os.Open(o.Adapter)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	info.Digest = fmt.Sprintf("%x", h.Sum(nil))
	o.info = &info
	return nil
}

func adapterCommand(ctx context.Context, bin, action string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, action)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LANG=" + os.Getenv("LANG"), "TMPDIR=" + os.TempDir()}
	return cmd
}

type harness struct {
	variant      Variant
	systemPrompt string
	token        string
	baseURL      string
	client       *http.Client
	close        func()
}

// One process owns one variant, even when multiple conversations run at once.
// The API key and one-use startup response travel only over anonymous pipes.
func newHarness(ctx context.Context, opt Options, workDir string, log *os.File, s *Suite, v Variant) (*harness, error) {
	key, err := variantKey(opt, v)
	if err != nil {
		return nil, err
	}
	role, err := variantRolePrompt(s, v, opt.info.Role)
	if err != nil {
		return nil, err
	}
	cmd := adapterCommand(ctx, opt.Adapter, "serve")
	cmd.Stderr = log
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stop := func() {
		_ = in.Close()
		timer := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
		defer timer.Stop()
		_ = cmd.Wait()
	}
	ready := false
	defer func() {
		if !ready {
			stop()
		}
	}()
	timeout := time.AfterFunc(time.Minute, func() { _ = cmd.Process.Kill() })
	defer timeout.Stop()
	provider, model := opt.info.adapterNames(v.Provider, v.Model)
	if err := json.NewEncoder(in).Encode(map[string]any{
		"protocol": adapterProtocol, "work_dir": filepath.Join(workDir, v.Name), "pi_bin": opt.PiBin,
		"provider": provider, "model": model, "api_key": key, "role": role, "thinking": v.Thinking,
		"exclude_tools": v.ExcludeTools, "extensions": v.Extensions,
	}); err != nil {
		return nil, fmt.Errorf("configure adapter: %w", err)
	}
	var reply struct {
		Protocol     int    `json:"protocol"`
		URL          string `json:"url"`
		Token        string `json:"token"`
		SystemPrompt string `json:"system_prompt"`
	}
	if err := json.NewDecoder(out).Decode(&reply); err != nil {
		return nil, fmt.Errorf("start %s: see server.log: %w", v.Name, err)
	}
	u, err := url.Parse(reply.URL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || reply.Protocol != adapterProtocol || reply.Token == "" || reply.SystemPrompt == "" {
		return nil, fmt.Errorf("invalid adapter response for %s", v.Name)
	}
	ready = true
	return &harness{variant: v, systemPrompt: reply.SystemPrompt, token: reply.Token, baseURL: reply.URL, client: &http.Client{Timeout: 2 * time.Minute}, close: stop}, nil
}

func variantKey(opt Options, v Variant) (string, error) {
	provider, _ := opt.info.adapterNames(v.Provider, v.Model)
	name, ok := opt.info.ProviderEnv[provider]
	if !ok {
		return "", fmt.Errorf("variant %q: unknown provider %q", v.Name, v.Provider)
	}
	if v.Provider == mockProvider {
		return "mock-key", nil
	}
	if v.APIKeyEnv != "" {
		name = v.APIKeyEnv
	}
	key := opt.Env(name)
	if key == "" {
		return "", fmt.Errorf("variant %q: %s is not set (load it with -env-file or export it)", v.Name, name)
	}
	return key, nil
}
