package reranker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/credentials"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

const (
	configKey       = "reranker.config"
	secretNamespace = "reranker"
	secretName      = "default"
)

type Config struct {
	Enabled          bool    `json:"enabled"`
	Endpoint         string  `json:"endpoint"`
	Model            string  `json:"model"`
	TopN             int     `json:"topN"`
	TimeoutMS        int     `json:"timeoutMs"`
	ScoreWeight      float64 `json:"scoreWeight"`
	APIKeyConfigured bool    `json:"apiKeyConfigured"`
}

type storedConfig struct {
	Enabled     bool    `json:"enabled"`
	Endpoint    string  `json:"endpoint"`
	Model       string  `json:"model"`
	TopN        int     `json:"topN"`
	TimeoutMS   int     `json:"timeoutMs"`
	ScoreWeight float64 `json:"scoreWeight"`
}

type UpdateInput struct {
	Enabled     bool
	Endpoint    string
	Model       string
	TopN        int
	TimeoutMS   int
	ScoreWeight float64
	APIKey      *credentials.Mutation
}

func DefaultConfig() Config {
	return Config{
		Enabled:          false,
		Endpoint:         "",
		Model:            "BAAI/bge-reranker-v2-m3",
		TopN:             12,
		TimeoutMS:        2500,
		ScoreWeight:      0.65,
		APIKeyConfigured: false,
	}
}

func normalizeStored(s storedConfig) (storedConfig, error) {
	s.Endpoint = strings.TrimSpace(s.Endpoint)
	s.Model = strings.TrimSpace(s.Model)
	if s.TopN < 1 || s.TopN > maxDocuments {
		return storedConfig{}, errors.New("reranker_invalid_top_n")
	}
	if s.TimeoutMS < 200 || s.TimeoutMS > 15000 {
		return storedConfig{}, errors.New("reranker_invalid_timeout")
	}
	if math.IsNaN(s.ScoreWeight) || math.IsInf(s.ScoreWeight, 0) || s.ScoreWeight < 0 || s.ScoreWeight > 1 {
		return storedConfig{}, errors.New("reranker_invalid_weight")
	}
	if _, err := jsjson.UTF8Text(s.Model); err != nil || len(s.Model) > 256 {
		return storedConfig{}, errors.New("reranker_invalid_model")
	}
	if s.Enabled && s.Model == "" {
		return storedConfig{}, errors.New("reranker_invalid_model")
	}
	if s.Endpoint != "" {
		if _, _, _, err := ValidateEndpoint(s.Endpoint); err != nil {
			return storedConfig{}, err
		}
	} else if s.Enabled {
		return storedConfig{}, &CodedError{Code: CodeInvalidURL}
	}
	return s, nil
}

// Store persists Reranker configuration exclusively through recovery.Authority
// and credentials.Store without creating unguarded SQLite tables.
type Store struct {
	main        *sql.DB
	authority   *recovery.Authority
	credentials *credentials.Store
	reader      *recovery.ReadPublisher
	client      *Client
}

func NewStore(main *sql.DB, authority *recovery.Authority, creds *credentials.Store, reader *recovery.ReadPublisher, client *Client) (*Store, error) {
	if main == nil || authority == nil || creds == nil {
		return nil, errors.New("reranker_store_dependencies_required")
	}
	if reader != nil && !reader.OwnedBy(main, authority) {
		return nil, errors.New("reranker_reader_mismatch")
	}
	if client == nil {
		client = &Client{}
	}
	return &Store{main: main, authority: authority, credentials: creds, reader: reader, client: client}, nil
}

func (s *Store) OwnedBy(main *sql.DB, authority *recovery.Authority) bool {
	return s != nil && s.main == main && s.authority == authority
}

func ReadConfigOn(ctx context.Context, conn *sql.Conn) (Config, error) {
	cfg := DefaultConfig()
	var raw string
	err := conn.QueryRowContext(ctx, "SELECT value FROM config WHERE key=?", configKey).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Config{}, err
	}
	if err == nil && raw != "" {
		var stored storedConfig
		if jsonErr := json.Unmarshal([]byte(raw), &stored); jsonErr == nil {
			cfg.Enabled = stored.Enabled
			cfg.Endpoint = stored.Endpoint
			cfg.Model = stored.Model
			if stored.TopN >= 1 && stored.TopN <= maxDocuments {
				cfg.TopN = stored.TopN
			}
			if stored.TimeoutMS >= 200 && stored.TimeoutMS <= 15000 {
				cfg.TimeoutMS = stored.TimeoutMS
			}
			if !math.IsNaN(stored.ScoreWeight) && !math.IsInf(stored.ScoreWeight, 0) && stored.ScoreWeight >= 0 && stored.ScoreWeight <= 1 {
				cfg.ScoreWeight = stored.ScoreWeight
			}
		}
	}
	var hasKey bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM secrets WHERE namespace=? AND name=?)", secretNamespace, secretName).Scan(&hasKey); err != nil {
		return Config{}, err
	}
	cfg.APIKeyConfigured = hasKey
	return cfg, nil
}

func (s *Store) Get(ctx context.Context) (Config, error) {
	var out Config
	err := s.authority.PublishSnapshot(ctx, s.main, s.reader, func(conn *sql.Conn) ([]byte, error) {
		cfg, e := ReadConfigOn(ctx, conn)
		if e != nil {
			return nil, e
		}
		return json.Marshal(cfg)
	}, func(raw []byte) error {
		return json.Unmarshal(raw, &out)
	})
	return out, err
}

func (s *Store) Save(ctx context.Context, in UpdateInput) (Config, error) {
	stored, err := normalizeStored(storedConfig{
		Enabled:     in.Enabled,
		Endpoint:    in.Endpoint,
		Model:       in.Model,
		TopN:        in.TopN,
		TimeoutMS:   in.TimeoutMS,
		ScoreWeight: in.ScoreWeight,
	})
	if err != nil {
		return Config{}, err
	}
	rawBytes, err := json.Marshal(stored)
	if err != nil {
		return Config{}, err
	}
	rawText := string(rawBytes)
	applyConfig := func(tx *recovery.MainMutation) error {
		_, e := tx.Exec("INSERT INTO main.config(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", configKey, rawText)
		return e
	}
	if in.APIKey != nil && in.APIKey.Action != "" && in.APIKey.Action != "preserve" {
		changes := []credentials.Change{{Namespace: secretNamespace, Name: secretName, Mutation: in.APIKey}}
		if _, err := s.credentials.ApplyWith(ctx, changes, applyConfig); err != nil {
			return Config{}, err
		}
	} else {
		if _, err := s.authority.PrepareOrderedWrite(ctx, s.main, func(*recovery.MainRead) (recovery.OrderedWritePlan, error) {
			return recovery.OrderedWritePlan{
				MinimumReader: 1,
				Steps:         []recovery.OrderedWriteStep{{Apply: applyConfig}},
			}, nil
		}); err != nil {
			return Config{}, err
		}
	}
	return s.Get(ctx)
}

func (s *Store) Probe(ctx context.Context, endpointOverride, modelOverride string, apiKeyOverride *string, timeoutMS int) (ProbeReport, error) {
	cfg, err := s.Get(ctx)
	if err != nil {
		return ProbeReport{}, err
	}
	endpoint := strings.TrimSpace(endpointOverride)
	if endpoint == "" {
		endpoint = cfg.Endpoint
	}
	model := strings.TrimSpace(modelOverride)
	if model == "" {
		model = cfg.Model
	}
	if timeoutMS < 200 || timeoutMS > 15000 {
		timeoutMS = cfg.TimeoutMS
	}
	apiKey := ""
	if apiKeyOverride != nil {
		apiKey = strings.TrimSpace(*apiKeyOverride)
	} else if cfg.APIKeyConfigured {
		secret, ok, err := s.credentials.GetPublished(ctx, s.reader, secretNamespace, secretName)
		if err != nil {
			return ProbeReport{}, err
		}
		if ok {
			apiKey = secret
		}
	}
	return s.client.Probe(ctx, endpoint, apiKey, model, timeoutMS), nil
}

// Score implements memoryservice.RerankerPort strictly outside SQLite transactions.
func (s *Store) Score(ctx context.Context, query string, documents []string) ([]float64, float64, bool, error) {
	if s == nil || len(documents) == 0 {
		return nil, 0, false, nil
	}
	cfg, err := s.Get(ctx)
	if err != nil || !cfg.Enabled || cfg.Endpoint == "" || cfg.Model == "" {
		return nil, 0, false, err
	}
	apiKey := ""
	if cfg.APIKeyConfigured {
		secret, ok, err := s.credentials.GetPublished(ctx, s.reader, secretNamespace, secretName)
		if err != nil {
			return nil, 0, false, err
		}
		if ok {
			apiKey = secret
		}
	}
	limit := len(documents)
	if cfg.TopN > 0 && cfg.TopN < limit {
		limit = cfg.TopN
	}
	scores, _, err := s.client.Score(ctx, ScoreRequest{
		Endpoint:  cfg.Endpoint,
		APIKey:    apiKey,
		Model:     cfg.Model,
		Query:     query,
		Documents: documents[:limit],
		TopN:      limit,
		TimeoutMS: cfg.TimeoutMS,
	})
	if err != nil {
		return nil, 0, true, err
	}
	return scores, cfg.ScoreWeight, true, nil
}
