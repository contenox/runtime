package localaiapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/contenox/runtime/runtime/inferencesetup"
)

type searchChoice struct {
	Provider string `json:"provider"`
	Label    string `json:"label"`
	Model    string `json:"model"`
}

type searchSetup struct {
	Enabled  bool           `json:"enabled"`
	Model    string         `json:"model"`
	Provider string         `json:"provider"`
	Revision string         `json:"revision"`
	Choices  []searchChoice `json:"choices"`
}

func (h *handler) searchConfiguration(ctx context.Context) (searchSetup, error) {
	config, err := h.setup.Configuration(ctx)
	result := searchSetup{Choices: []searchChoice{}}
	if err != nil {
		return result, err
	}
	result.Choices = searchChoices(config)
	for _, role := range config.Roles {
		if role.Role == inferencesetup.RoleEmbedding {
			result.Enabled, result.Model, result.Provider, result.Revision = role.Enabled && role.State == "available", role.Model, role.Provider, role.Revision
		}
	}
	return result, nil
}

func searchChoices(config inferencesetup.Configuration) []searchChoice {
	choices := []searchChoice{}
	connections := availableProviders(config)
	for _, m := range config.Models {
		p, ok := connections[m.Provider]
		if ok && m.Embed {
			choices = append(choices, searchChoice{Provider: m.Provider, Label: p.Name, Model: m.Name})
		}
	}
	return choices
}

func (h *handler) getSearchSetup(w http.ResponseWriter, r *http.Request) {
	cfg, err := h.searchConfiguration(r.Context())
	if err != nil {
		fail(w, 500, err)
		return
	}
	reply(w, 200, cfg)
}

func (h *handler) updateSearchSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider, Model, Revision string
		Enabled                   *bool
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil || req.Enabled == nil || req.Revision == "" {
		fail(w, 400, errors.New("Select a workspace search setting."))
		return
	}
	ctx := r.Context()
	cfg, err := h.searchConfiguration(ctx)
	if err != nil {
		fail(w, 500, err)
		return
	}
	if cfg.Revision != req.Revision {
		fail(w, 409, inferencesetup.ErrConfigurationChanged)
		return
	}
	if *req.Enabled {
		found := false
		for _, choice := range cfg.Choices {
			if choice.Provider == req.Provider && choice.Model == req.Model {
				found = true
				break
			}
		}
		if !found {
			fail(w, 422, errors.New("Choose an embedding model offered by a connected provider."))
			return
		}
		err = h.assignSearch(ctx, req.Provider, req.Model, req.Revision)
	} else {
		err = h.setup.SetReviewedRoleEnabled(ctx, inferencesetup.RoleEmbedding, false, req.Revision)
	}
	if err != nil {
		code := http.StatusUnprocessableEntity
		if errors.Is(err, inferencesetup.ErrConfigurationChanged) {
			code = http.StatusConflict
		}
		fail(w, code, err)
		return
	}
	h.getSearchSetup(w, r)
}

func (h *handler) assignSearch(ctx context.Context, provider, model, revision string) error {
	proposal := inferencesetup.RouteProposal{
		Assignment:   inferencesetup.Assignment{Role: inferencesetup.RoleEmbedding, Provider: provider, Model: model},
		RoleRevision: revision, SettingsChange: inferencesetup.PreserveSettings,
	}
	review, err := h.setup.Review(ctx, []inferencesetup.RouteProposal{proposal})
	if err != nil {
		return err
	}
	verified, err := h.setup.Apply(ctx, review, inferencesetup.SourceUser)
	if err != nil {
		return err
	}
	return h.setup.SetReviewedRoleEnabled(ctx, inferencesetup.RoleEmbedding, true, verified[0].ConfigurationRevision)
}
