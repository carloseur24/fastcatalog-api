// Package workers contains the Go implementations of the background Google and
// image jobs that used to run as Node scripts.
package workers

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	driveReadScope    = "https://www.googleapis.com/auth/drive.readonly"
	driveWriteScope   = "https://www.googleapis.com/auth/drive"
	sheetsReadScope   = "https://www.googleapis.com/auth/spreadsheets.readonly"
	defaultBillsID    = "1a5_MWi1SLWB_ti_99OzJ7fo6mh4igLAL"
	driveAPIBase      = "https://www.googleapis.com/drive/v3"
	driveUploadBase   = "https://www.googleapis.com/upload/drive/v3"
	sheetsAPIBase     = "https://sheets.googleapis.com/v4"
	googleCDNBase     = "https://lh3.googleusercontent.com/d"
	defaultCatalogAPI = "http://127.0.0.1:8080"
)

// Options configures a Worker. The zero value uses the process environment,
// slog.Default(), and the real Google/API hosts.
type Options struct {
	Env    func(string) string
	Logger *slog.Logger

	// Overrides used by tests.
	HTTPClient      *http.Client
	RetryBase       time.Duration
	DriveBase       string
	DriveUploadBase string
	SheetsBase      string
	CatalogBase     string
	GoogleCDNBase   string
	OAuthEndpoint   *oauth2.Endpoint
	Now             func() time.Time
}

type Worker struct {
	env             func(string) string
	log             *slog.Logger
	httpClient      *http.Client
	RetryBase       time.Duration
	driveBase       string
	driveUploadBase string
	sheetsBase      string
	catalogBase     string
	googleCDNBase   string
	oauthEndpoint   oauth2.Endpoint
	now             func() time.Time
}

func New(opts Options) *Worker {
	w := &Worker{
		env:             opts.Env,
		log:             opts.Logger,
		httpClient:      opts.HTTPClient,
		RetryBase:       opts.RetryBase,
		driveBase:       opts.DriveBase,
		driveUploadBase: opts.DriveUploadBase,
		sheetsBase:      opts.SheetsBase,
		catalogBase:     opts.CatalogBase,
		googleCDNBase:   opts.GoogleCDNBase,
		now:             opts.Now,
	}
	if w.env == nil {
		w.env = os.Getenv
	}
	if w.log == nil {
		w.log = slog.Default()
	}
	if w.httpClient == nil {
		w.httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	if w.driveBase == "" {
		w.driveBase = driveAPIBase
	}
	if w.driveUploadBase == "" {
		w.driveUploadBase = driveUploadBase
	}
	if w.sheetsBase == "" {
		w.sheetsBase = sheetsAPIBase
	}
	if w.catalogBase == "" {
		w.catalogBase = defaultCatalogAPI
	}
	if w.googleCDNBase == "" {
		w.googleCDNBase = googleCDNBase
	}
	if w.oauthEndpoint.AuthURL == "" {
		w.oauthEndpoint = google.Endpoint
	}
	if opts.OAuthEndpoint != nil {
		w.oauthEndpoint = *opts.OAuthEndpoint
	}
	if w.now == nil {
		w.now = time.Now
	}
	return w
}

func (w *Worker) logger() *slog.Logger { return w.log }

func (w *Worker) getenv(key string) string {
	value := w.env(key)
	if value == "" {
		value = os.Getenv(key)
	}
	return strings.TrimSpace(value)
}

func (w *Worker) envOr(key, fallback string) string {
	if value := w.getenv(key); value != "" {
		return value
	}
	return fallback
}

type oauthCredentials struct {
	clientID     string
	clientSecret string
	refreshToken string
}

func (w *Worker) oauthFromEnv() *oauthCredentials {
	id := w.getenv("GOOGLE_OAUTH_CLIENT_ID")
	secret := w.getenv("GOOGLE_OAUTH_CLIENT_SECRET")
	refresh := w.getenv("GOOGLE_OAUTH_REFRESH_TOKEN")
	if id == "" || secret == "" || refresh == "" {
		return nil
	}
	return &oauthCredentials{clientID: id, clientSecret: secret, refreshToken: refresh}
}

type serviceAccountCredentials struct {
	email      string
	privateKey string
}

func (w *Worker) serviceAccountFromEnv() *serviceAccountCredentials {
	email := w.getenv("GOOGLE_SERVICE_ACCOUNT_EMAIL")
	key := strings.ReplaceAll(w.env("GOOGLE_SERVICE_ACCOUNT_PRIVATE_KEY"), `\n`, "\n")
	if email == "" || strings.TrimSpace(key) == "" {
		return nil
	}
	return &serviceAccountCredentials{email: email, privateKey: key}
}

func (w *Worker) oauthClient(ctx context.Context, creds *oauthCredentials, scopes ...string) (*http.Client, oauth2.TokenSource) {
	cfg := &oauth2.Config{
		ClientID:     creds.clientID,
		ClientSecret: creds.clientSecret,
		Endpoint:     w.oauthEndpoint,
		Scopes:       scopes,
	}
	ts := cfg.TokenSource(ctx, &oauth2.Token{RefreshToken: creds.refreshToken})
	return oauth2.NewClient(ctx, oauth2.ReuseTokenSource(nil, ts)), ts
}

func (w *Worker) serviceAccountClient(ctx context.Context, creds *serviceAccountCredentials, scope string) (*http.Client, error) {
	credsJSON := []byte(`{"type":"service_account","client_email":` + quoteJSON(creds.email) + `,"private_key":` + quoteJSON(creds.privateKey) + `,"token_uri":` + quoteJSON(w.oauthEndpoint.TokenURL) + `}`)
	conf, err := google.JWTConfigFromJSON(credsJSON, scope)
	if err != nil {
		return nil, err
	}
	return conf.Client(ctx), nil
}

func quoteJSON(value string) string {
	var b strings.Builder
	b.Grow(len(value) + 2)
	b.WriteByte('"')
	for _, r := range value {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
