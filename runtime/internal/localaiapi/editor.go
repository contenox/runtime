package localaiapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/contenox/runtime/runtime/inferencesetup"
	"github.com/contenox/runtime/runtime/modelregistry"
	"github.com/contenox/runtime/runtime/runtimestate"
)

type editorChoice struct {
	searchChoice
	Mode    string `json:"mode"`
	Declare bool   `json:"-"`
}

type editorSetup struct {
	Choices     []editorChoice `json:"choices"`
	Model       string         `json:"model"`
	Provider    string         `json:"provider"`
	Revision    string         `json:"revision"`
	Fingerprint string         `json:"fingerprint"`
}

func (h *handler) editorConfiguration(ctx context.Context) (editorSetup, error) {
	result := editorSetup{Choices: []editorChoice{}}
	cfg, err := h.setup.Configuration(ctx)
	if err != nil {
		return result, err
	}
	result.Choices = editorChoices(cfg)
	for _, r := range cfg.Roles {
		if r.Role == inferencesetup.RoleAutocomplete {
			result.Model, result.Provider, result.Revision = r.Model, runtimestate.ConnectionSelector(r.ConnectionID), r.Revision
			if r.State == "available" && r.Verification != nil {
				result.Fingerprint = r.Verification.Fingerprint
			}
		}
	}
	return result, nil
}

func availableProviders(cfg inferencesetup.Configuration) map[string]inferencesetup.ProviderConnection {
	providers := map[string]inferencesetup.ProviderConnection{}
	for _, p := range cfg.Providers {
		if p.State == "available" && p.DiscoveryState == "available" {
			providers[p.Selector] = p
		}
	}
	return providers
}

func editorChoices(cfg inferencesetup.Configuration) []editorChoice {
	choices := []editorChoice{}
	providers := availableProviders(cfg)
	for _, m := range cfg.Models {
		p, ok := providers[m.Provider]
		if !ok {
			continue
		}
		mode := m.CompletionMode
		if mode == "" {
			if p.Type == "modeld" || p.Type == "local" {
				continue
			}
			switch {
			case m.Prompt:
				mode = modelregistry.CompletionPrompt
			case m.Chat:
				mode = modelregistry.CompletionInstruct
			default:
				continue
			}
		}
		resolved := m
		resolved.CompletionMode = mode
		if resolved.ValidateCompletion() != nil {
			continue
		}
		choices = append(choices, editorChoice{searchChoice{m.Provider, p.Name, m.Name}, mode, m.CompletionMode == ""})
	}
	return choices
}

func (h *handler) getEditorSetup(w http.ResponseWriter, r *http.Request) {
	cfg, err := h.editorConfiguration(r.Context())
	if err != nil {
		fail(w, 500, err)
		return
	}
	reply(w, 200, cfg)
}

func (h *handler) assignAutocomplete(ctx context.Context, provider, model, revision string) error {
	p := inferencesetup.RouteProposal{Assignment: inferencesetup.Assignment{Role: inferencesetup.RoleAutocomplete, Provider: provider, Model: model}, RoleRevision: revision, SettingsChange: inferencesetup.PreserveSettings}
	review, err := h.setup.Review(ctx, []inferencesetup.RouteProposal{p})
	if err != nil {
		return err
	}
	_, err = h.setup.Apply(ctx, review, inferencesetup.SourceUser)
	return err
}

func (h *handler) updateEditorSetup(w http.ResponseWriter, r *http.Request) {
	var req struct{ Model, Provider, Revision, Mode string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil || req.Revision == "" {
		fail(w, 400, errors.New("Choose an autocomplete model."))
		return
	}
	ctx := r.Context()
	cfg, err := h.editorConfiguration(ctx)
	if err != nil {
		fail(w, 500, err)
		return
	}
	if cfg.Revision != req.Revision {
		fail(w, 409, inferencesetup.ErrConfigurationChanged)
		return
	}
	for _, m := range cfg.Choices {
		if m.Model != req.Model || m.Provider != req.Provider {
			continue
		}
		if req.Mode != "" && req.Mode != m.Mode {
			fail(w, 409, inferencesetup.ErrConfigurationChanged)
			return
		}
		if cfg.Model == m.Model && cfg.Provider == m.Provider && cfg.Fingerprint != "" {
			reply(w, 200, cfg)
			return
		}
		if m.Declare {
			if err := h.setup.DeclareCompletion(ctx, m.Provider, m.Model, m.Mode); err != nil {
				fail(w, 422, err)
				return
			}
		}
		if err := h.assignAutocomplete(ctx, m.Provider, m.Model, cfg.Revision); err != nil {
			status := 422
			if errors.Is(err, inferencesetup.ErrConfigurationChanged) {
				status = 409
			}
			fail(w, status, err)
			return
		}
		h.getEditorSetup(w, r)
		return
	}
	fail(w, 422, errors.New("Choose a model offered by a connected provider."))
}

type documentCompleter interface {
	CompleteDocument(context.Context, inferencesetup.Assignment, string, string, string, bool) (string, error)
}

func (h *handler) completeDocument(w http.ResponseWriter, r *http.Request) {
	var req struct{ Prefix, Suffix, Revision, Fingerprint, Language, EditorID string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 48<<10)).Decode(&req); err != nil || req.Revision == "" || req.Fingerprint == "" || len(req.EditorID) > 80 || req.Prefix == "" && req.Suffix == "" || utf8.RuneCountInString(req.Prefix) > 3000 || utf8.RuneCountInString(req.Suffix) > 800 {
		fail(w, 400, errors.New("Provide a short excerpt around the cursor and the reviewed autocomplete model."))
		return
	}
	ctx := r.Context()
	current := func() (inferencesetup.Assignment, error) {
		role, err := h.setup.VerifiedRole(ctx, inferencesetup.RoleAutocomplete)
		if err != nil {
			return role.Assignment, err
		}
		if role.Revision != req.Revision || role.Verification.Fingerprint != req.Fingerprint {
			return role.Assignment, inferencesetup.ErrConfigurationChanged
		}
		return role.Assignment, nil
	}
	route, err := current()
	if err != nil {
		fail(w, 409, err)
		return
	}
	factory, ok := h.setup.ModelFactory().(documentCompleter)
	if !ok {
		fail(w, 503, errors.New("Editor autocomplete is unavailable."))
		return
	}
	prose := req.Language == "plaintext" || req.Language == "markdown" || req.Language == ""
	suggestion, err := factory.CompleteDocument(ctx, route, req.Prefix, req.Suffix, req.EditorID, prose)
	if err != nil {
		fail(w, 422, err)
		return
	}
	if _, err := current(); err != nil {
		fail(w, 409, err)
		return
	}
	reply(w, 200, map[string]string{"text": documentInsertion(suggestion, req.Prefix, req.Suffix, prose)})
}

func documentInsertion(text, prefix, suffix string, prose bool) string {
	if prose {
		// Instructed models may return the completed sentence, including the
		// words already visible before the cursor. Preserve boundary whitespace.
		if len(strings.Fields(prefix)) >= 2 && strings.HasPrefix(text, prefix) {
			text = strings.TrimPrefix(text, prefix)
		} else if line := prefix[strings.LastIndexByte(prefix, '\n')+1:]; len(strings.Fields(line)) >= 2 {
			text = strings.TrimPrefix(text, line)
		}
		// Native FIM models sometimes write through the next paragraph. Offer
		// one line at a time and suppress an echoed suffix even at end of file.
		text, _, _ = strings.Cut(strings.TrimLeft(text, "\r\n"), "\n")
		text = strings.TrimSuffix(text, "\r")
		line, _, _ := strings.Cut(strings.TrimSpace(suffix), "\n")
		if line != "" && strings.HasSuffix(text, line) {
			insertion := strings.TrimSuffix(text, line)
			if suffix != strings.TrimLeft(suffix, " \t\r\n") {
				insertion = strings.TrimRight(insertion, " \t")
			}
			return insertion
		}
	}
	return strings.TrimSuffix(text, suffix)
}
