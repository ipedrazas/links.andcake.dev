// Package auth knows who people are. A person proves they own an email
// address by following a link sent to it; from then on a session cookie
// stands for them in that browser. There are no passwords.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ipedrazas/links.andcake.dev/internal/jobs"
	sender "github.com/ipedrazas/links.andcake.dev/internal/mail"
	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
)

const (
	// LinkLifetime is how long a sign-in link works.
	LinkLifetime = 15 * time.Minute
	// SessionLifetime is how long a session lasts after it was last used.
	SessionLifetime = 30 * 24 * time.Hour
	// A session in use is given its full lifetime again, but no more often
	// than this, so that most requests only read.
	sessionRenewAfter = 24 * time.Hour

	limitPeriod = time.Hour

	// MaxNameLength is the longest display name, in characters.
	MaxNameLength = 80
)

// ErrInvalidLink is returned for a sign-in link that cannot be used: it is
// not one of ours, has been used, or has expired.
var ErrInvalidLink = errors.New("the sign-in link is not valid")

// ErrNoSession is returned when a session token does not name a session
// that is still good.
var ErrNoSession = errors.New("not signed in")

// ErrRateLimited is returned when too many links have been asked for.
var ErrRateLimited = errors.New("too many requests")

// InputError explains, in words fit to show a person, what is wrong with
// something they typed. Field is "email" or "name".
type InputError struct{ Field, Reason string }

func (e *InputError) Error() string { return e.Reason }

// User is a signed-in person.
type User struct {
	ID    uuid.UUID
	Email string
	// Name is what other people see: the display name, or the first part
	// of the address for someone who has not chosen one.
	Name string
}

// LinkRequest asks for a sign-in link.
type LinkRequest = jobs.LoginLinkArgs

// LinkEnqueuer schedules the sending of a sign-in link.
type LinkEnqueuer interface {
	EnqueueLoginLink(ctx context.Context, request jobs.LoginLinkArgs) error
}

// Limits are how many sign-in links may be asked for in an hour.
type Limits struct {
	PerEmail int
	PerIP    int
}

// DefaultLimits suit real use: a person rarely needs more than a couple of
// links, and an office or a family shares one address.
var DefaultLimits = Limits{PerEmail: 5, PerIP: 30}

// Service signs people in and out.
type Service struct {
	pool      *pgxpool.Pool
	queries   *dbgen.Queries
	queue     LinkEnqueuer
	mail      sender.Sender
	appOrigin string
	limits    Limits
}

// Options configure a Service. The server needs Queue; the worker needs
// Mail and AppOrigin.
type Options struct {
	Queue LinkEnqueuer
	Mail  sender.Sender
	// AppOrigin is the public address of the app, which links point to.
	AppOrigin string
	Limits    Limits
}

// NewService returns an auth service.
func NewService(pool *pgxpool.Pool, options Options) *Service {
	if options.Limits == (Limits{}) {
		options.Limits = DefaultLimits
	}
	return &Service{
		pool: pool, queries: dbgen.New(pool),
		queue: options.Queue, mail: options.Mail, appOrigin: options.AppOrigin, limits: options.Limits,
	}
}

// RequestLink arranges for a sign-in link to be emailed, subject to the
// rate limits. It does not say whether the address has an account: the
// link is sent, or not, later and elsewhere.
func (s *Service) RequestLink(ctx context.Context, request LinkRequest, clientIP string) error {
	email, err := cleanEmail(request.Email)
	if err != nil {
		return err
	}
	request.Email = email
	request.DisplayName = strings.TrimSpace(request.DisplayName)
	if request.Create {
		if request.DisplayName, err = cleanName(request.DisplayName); err != nil {
			return err
		}
	}

	// Count against both limits before judging either, so that being over
	// one does not give free tries against the other.
	limited := false
	for key, limit := range map[string]int{
		"link:email:" + strings.ToLower(email): s.limits.PerEmail,
		"link:ip:" + ipKey(clientIP):           s.limits.PerIP,
	} {
		count, err := s.queries.CountInWindow(ctx, dbgen.CountInWindowParams{Key: key, Period: limitPeriod})
		if err != nil {
			return fmt.Errorf("count link requests: %w", err)
		}
		limited = limited || int(count) > limit
	}
	if limited {
		return ErrRateLimited
	}

	if err := s.queue.EnqueueLoginLink(ctx, request); err != nil {
		return fmt.Errorf("schedule sign-in link: %w", err)
	}
	return nil
}

// SendLink makes a sign-in link and emails it. The worker calls it. Someone
// who only asked to sign in, and has no account, is sent nothing.
func (s *Service) SendLink(ctx context.Context, request LinkRequest) error {
	var user dbgen.User
	var err error
	if request.Create {
		user, err = s.queries.UpsertUser(ctx, dbgen.UpsertUserParams{Email: request.Email})
	} else {
		user, err = s.queries.GetUserByEmail(ctx, request.Email)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("find user: %w", err)
	}
	if user.DisabledAt != nil {
		return nil
	}

	token, err := newToken()
	if err != nil {
		return err
	}
	err = s.queries.CreateLoginToken(ctx, dbgen.CreateLoginTokenParams{
		TokenHash:   hash(token),
		UserID:      user.ID,
		DisplayName: optional(request.DisplayName),
		SourceUrl:   optional(request.SourceURL),
		Lifetime:    LinkLifetime,
	})
	if err != nil {
		return fmt.Errorf("store sign-in link: %w", err)
	}

	text := "Hello,\n\nFollow this link to sign in to Snapshot & Comment:\n\n" +
		s.appOrigin + "/auth/verify?token=" + token + "\n\n" +
		fmt.Sprintf("It works once and expires in %d minutes.", int(LinkLifetime.Minutes()))
	if request.SourceURL != "" {
		text += " Once you are signed in, your review of " + request.SourceURL + " starts."
	}
	text += "\n\nIf you did not ask for this, you can ignore this email. Nobody can sign in without the link.\n"
	return s.mail.Send(ctx, sender.Message{
		To:      user.Email,
		Subject: "Your sign-in link for Snapshot & Comment",
		Text:    text,
	})
}

// CheckLink reports the address a sign-in link would sign in, without
// using the link up.
func (s *Service) CheckLink(ctx context.Context, token string) (email string, err error) {
	row, err := s.queries.GetUsableLoginToken(ctx, hash(token))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalidLink
	}
	if err != nil {
		return "", fmt.Errorf("get sign-in link: %w", err)
	}
	return row.Email, nil
}

// SignedIn is what using a sign-in link gives.
type SignedIn struct {
	User User
	// SessionToken goes in the person's cookie. It is not stored.
	SessionToken string
	// SourceURL is the page the person asked to review when they asked for
	// the link, if they did.
	SourceURL string
}

// SignIn uses up a sign-in link and starts a session.
func (s *Service) SignIn(ctx context.Context, token string) (*SignedIn, error) {
	sessionToken, err := newToken()
	if err != nil {
		return nil, err
	}

	var result *SignedIn
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)
		link, err := queries.UseLoginToken(ctx, hash(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidLink
		}
		if err != nil {
			return fmt.Errorf("use sign-in link: %w", err)
		}
		user, err := queries.SetDisplayNameIfNone(ctx, dbgen.SetDisplayNameIfNoneParams{ID: link.UserID, DisplayName: link.DisplayName})
		if err != nil {
			return fmt.Errorf("name user: %w", err)
		}
		if user.DisabledAt != nil {
			return ErrInvalidLink
		}
		err = queries.CreateSession(ctx, dbgen.CreateSessionParams{
			TokenHash: hash(sessionToken), UserID: user.ID, Lifetime: SessionLifetime,
		})
		if err != nil {
			return fmt.Errorf("create session: %w", err)
		}
		result = &SignedIn{User: userFrom(user), SessionToken: sessionToken}
		if link.SourceUrl != nil {
			result.SourceURL = *link.SourceUrl
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Session returns who a session token stands for. Renewed is true if the
// session was given its full lifetime again, in which case the cookie
// should be too.
func (s *Service) Session(ctx context.Context, sessionToken string) (user User, renewed bool, err error) {
	if sessionToken == "" {
		return User{}, false, ErrNoSession
	}
	tokenHash := hash(sessionToken)
	row, err := s.queries.GetSessionUser(ctx, tokenHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, false, ErrNoSession
	}
	if err != nil {
		return User{}, false, fmt.Errorf("get session: %w", err)
	}
	if row.SecondsLeft < (SessionLifetime - sessionRenewAfter).Seconds() {
		if err := s.queries.ExtendSession(ctx, dbgen.ExtendSessionParams{TokenHash: tokenHash, Lifetime: SessionLifetime}); err != nil {
			return User{}, false, fmt.Errorf("extend session: %w", err)
		}
		renewed = true
	}
	return userFrom(row.User), renewed, nil
}

// SignOut ends a session. Ending one that does not exist is not an error.
func (s *Service) SignOut(ctx context.Context, sessionToken string) error {
	if sessionToken == "" {
		return nil
	}
	if err := s.queries.DeleteSession(ctx, hash(sessionToken)); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// Cleanup deletes what has expired: links, sessions and old rate-limit
// counts. The worker runs it now and then.
func (s *Service) Cleanup(ctx context.Context) error {
	if _, err := s.queries.DeleteOldLoginTokens(ctx); err != nil {
		return fmt.Errorf("delete old sign-in links: %w", err)
	}
	if _, err := s.queries.DeleteExpiredSessions(ctx); err != nil {
		return fmt.Errorf("delete expired sessions: %w", err)
	}
	if _, err := s.queries.DeleteOldRateLimits(ctx); err != nil {
		return fmt.Errorf("delete old rate limits: %w", err)
	}
	return nil
}

func userFrom(row dbgen.User) User {
	name, _, _ := strings.Cut(row.Email, "@")
	if row.DisplayName != nil && strings.TrimSpace(*row.DisplayName) != "" {
		name = *row.DisplayName
	}
	return User{ID: row.ID, Email: row.Email, Name: name}
}

// newToken returns a secret nobody could guess: 256 random bits.
func newToken() (string, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", fmt.Errorf("make token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(secret), nil
}

// hash is what is stored in place of a token. The tokens are long and
// random, so a plain hash is enough: there is nothing to guess.
func hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// cleanEmail checks an address a person typed and returns it trimmed.
func cleanEmail(raw string) (string, error) {
	email := strings.TrimSpace(raw)
	invalid := &InputError{Field: "email", Reason: "Enter an email address, like name@example.com."}
	if email == "" || len(email) > 254 {
		return "", invalid
	}
	parsed, err := mail.ParseAddress(email)
	// The parser also takes "Name <address>" and comments; we want only a
	// bare address.
	if err != nil || parsed.Address != email || parsed.Name != "" || strings.ContainsFunc(email, unicode.IsSpace) {
		return "", invalid
	}
	local, domain, _ := strings.Cut(email, "@")
	if local == "" || !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return "", invalid
	}
	return email, nil
}

// cleanName checks a display name a person typed and returns it trimmed.
func cleanName(raw string) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	switch {
	case name == "":
		return "", &InputError{Field: "name", Reason: "Enter the name other people will see next to your comments."}
	case utf8.RuneCountInString(name) > MaxNameLength:
		return "", &InputError{Field: "name", Reason: fmt.Sprintf("That name is too long; the limit is %d characters.", MaxNameLength)}
	case strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || !unicode.IsPrint(r) }):
		return "", &InputError{Field: "name", Reason: "That name has characters that cannot be shown."}
	}
	return name, nil
}

// ipKey is what an address is counted under. A home or phone often has a
// whole IPv6 /64 to itself, so those are counted together; counting single
// addresses would be no limit at all.
func ipKey(address string) string {
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return "unknown"
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	prefix, err := addr.Prefix(64)
	if err != nil {
		return "unknown"
	}
	return prefix.String()
}
