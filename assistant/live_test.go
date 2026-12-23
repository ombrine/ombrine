package assistant

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"browser/agent"
	"browser/profile"
)

// Live smoke tests against a real provider. Off by default; run with
//
//	BROWSERGO_ASSISTANT_LIVE=preset:model:/path/to/keyfile go test ./assistant -run Live -v
//
// e.g. opencode-go:deepseek-v4.1-flash:/path/key. The key is read from
// the file at runtime and never printed. A preset with no key (local
// servers) takes an empty path. -assistant.live.base overrides the base
// URL (local servers).

var liveBase = flag.String("assistant.live.base", "", "base URL override for the live test")

type liveCfg struct {
	cfg   ProviderConfig
	model string
	key   string
}

func liveSetup(t *testing.T) liveCfg {
	spec := os.Getenv("BROWSERGO_ASSISTANT_LIVE")
	if spec == "" {
		t.Skip("set BROWSERGO_ASSISTANT_LIVE=preset:model:keyfile")
	}
	parts := strings.SplitN(spec, ":", 3)
	if len(parts) < 2 {
		t.Fatal("BROWSERGO_ASSISTANT_LIVE must be preset:model[:keyfile]")
	}
	lc := liveCfg{cfg: ProviderConfig{ID: parts[0], Preset: parts[0], BaseURL: *liveBase}, model: parts[1]}
	if len(parts) == 3 && parts[2] != "" {
		b, err := os.ReadFile(parts[2])
		if err != nil {
			t.Fatal("cannot read the key file")
		}
		lc.key = strings.TrimSpace(string(b))
	}
	return lc
}

func (lc liveCfg) provider(t *testing.T, api API) Provider {
	cfg := lc.cfg
	p, err := NewProvider(cfg, lc.key, lc.model)
	if err != nil {
		t.Fatal(err)
	}
	if api != "" && p.API() != api {
		// force a specific wire API on the same endpoint (gateways)
		base := ""
		switch x := p.(type) {
		case *OpenAIChat:
			base = x.BaseURL
		case *Responses:
			base = x.BaseURL
		default:
			t.Skip("cannot switch API for this provider")
		}
		ep := Endpoint{BaseURL: base, Key: lc.key, Headers: map[string]string{"x-opencode-session": NewSessionID()}}
		switch api {
		case APIResponses:
			p = &Responses{Endpoint: ep}
		case APIOpenAI:
			pre := PresetByID(cfg.Preset)
			p = &OpenAIChat{Endpoint: ep, MaxTokensField: pre.MaxTokensField}
		}
	}
	return p
}

func TestLiveStream(t *testing.T) {
	lc := liveSetup(t)
	for _, api := range []API{APIOpenAI, APIResponses} {
		t.Run(string(api), func(t *testing.T) {
			p := lc.provider(t, api)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			var deltas int
			resp, err := p.Stream(ctx, &Request{Model: lc.model, MaxTokens: 300,
				Messages: []Message{TextMessage(RoleUser, "Reply with one short sentence about the moon.")}},
				func(e Event) {
					if e.Kind == EvText {
						deltas++
					}
				})
			if err != nil {
				t.Fatalf("%s: %v", api, err)
			}
			t.Logf("%s: %d deltas, stop=%s usage=%+v model=%q text=%q", api, deltas, resp.Stop, resp.Usage, resp.Model, resp.Message.Text())
			if resp.Message.Text() == "" {
				t.Errorf("empty answer")
			}
		})
	}
}

const livePage = `<!doctype html><title>Order form</title>
<h1>Pizza order</h1>
<p>Special of the day: <b id=special>Quattro Formaggi</b></p>
<label>Your name <input id=name></label>
<button id=greet onclick="document.getElementById('out').textContent='Hello, '+document.getElementById('name').value+'!'">Greet me</button>
<p id=out></p>`

func TestLiveTools(t *testing.T) {
	lc := liveSetup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, livePage)
	}))
	defer srv.Close()
	for _, api := range []API{APIOpenAI, APIResponses} {
		t.Run(string(api), func(t *testing.T) {
			prof := profile.OpenInMemory()
			defer prof.Close()
			host := agent.NewHeadless(agent.HeadlessConfig{Profile: prof, Width: 900, Height: 700, Scripting: true})
			defer host.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer cancel()
			if _, err := host.NewTab(ctx, srv.URL+"/"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(500 * time.Millisecond)
			br, err := OpenBrowser(BrowserOptions{Host: host, Scopes: DefaultScopes(), Label: "live test"})
			if err != nil {
				t.Fatal(err)
			}
			defer br.Close()
			ts := NewToolSet()
			if err := br.AddTools(ctx, ts); err != nil {
				t.Fatal(err)
			}
			var log []string
			cfg := &Config{
				Provider: lc.provider(t, api), Model: lc.model, MaxTokens: 2000, Tools: ts,
				System:          SystemPrompt(SystemPromptOptions{Now: time.Now(), BrowserTools: true, AskBeforeActing: true}),
				AskBeforeActing: true, MaxIterations: 12,
				Confirm: func(ctx context.Context, a Action) bool {
					log = append(log, "confirm: "+a.Title+" ["+a.Risk.String()+" "+a.Reason+"]")
					return true
				},
				OnEvent: func(e LoopEvent) {
					if e.Kind == LoopToolDone {
						log = append(log, "tool: "+e.Action.Tool+" "+e.Action.Title+" -> "+e.Summary)
					}
				},
			}
			conv := &Conversation{}
			err = Run(ctx, cfg, conv, TextMessage(RoleUser, "On the page I have open: tell me the special of the day, then type the name Ada into the name field and click the Greet me button. Finally tell me what greeting the page shows."))
			for _, l := range log {
				t.Log(l)
			}
			t.Logf("usage %+v; answer: %q", conv.Usage, conv.LastText())
			if err != nil && !errors.Is(err, ErrMaxIterations) {
				t.Fatalf("run: %v", err)
			}
			r, err := br.call(ctx, "browser_query", []byte(`{"selector":"#out"}`))
			if err != nil || !strings.Contains(r.Text(), "Hello, Ada!") {
				t.Errorf("the page does not show the greeting (err %v)", err)
			}
			if !strings.Contains(strings.ToLower(conv.LastText()), "ada") {
				t.Errorf("answer does not mention the greeting")
			}
		})
	}
}

func TestLiveBadKey(t *testing.T) {
	lc := liveSetup(t)
	lc.key = "sk-invalid-" + randomHex(8)
	p := lc.provider(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := p.Stream(ctx, &Request{Model: lc.model, MaxTokens: 20, Messages: []Message{TextMessage(RoleUser, "hi")}}, nil)
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("want an APIError, got %v", err)
	}
	t.Logf("bad key: %v", err)
	if ae.Status != 401 && ae.Status != 403 {
		t.Errorf("status %d, want 401/403", ae.Status)
	}
	if strings.Contains(err.Error(), lc.key) {
		t.Errorf("error contains the key")
	}
}
