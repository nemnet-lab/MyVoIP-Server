package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// discordUser は Discord の /users/@me のうち使う項目。
type discordUser struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
}

func (u discordUser) displayName() string {
	if u.GlobalName != "" {
		return u.GlobalName
	}
	return u.Username
}

var (
	errNotMember = errors.New("not a member of the guild")
	// errTokenRejected は利用者の Discord のトークンが使えない（期限切れ、または利用者が連携を解除した）
	errTokenRejected = errors.New("discord token rejected")
)

func (s *Server) discordScopes() string {
	if s.cfg.Web.DiscordGuildID != "" {
		// ギルドのメンバーかどうかとロールを確かめるため
		return "identify guilds.members.read"
	}
	return "identify"
}

func (s *Server) redirectURI() string { return s.cfg.PublicURL + "/auth/discord/callback" }

func (s *Server) authorizeURL(state string) string {
	q := url.Values{}
	q.Set("client_id", s.cfg.Web.DiscordClientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", s.redirectURI())
	q.Set("scope", s.discordScopes())
	q.Set("state", state)
	q.Set("prompt", "none")
	return s.cfg.DiscordAuthorizeURL + "?" + q.Encode()
}

// exchangeCode は認可コードを Discord のアクセストークンに交換し、トークンとその有効時間を返す。
func (s *Server) exchangeCode(ctx context.Context, code string) (string, time.Duration, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", s.redirectURI())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.DiscordAPI+"/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.SetBasicAuth(s.cfg.Web.DiscordClientID, s.cfg.Web.DiscordClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := s.discordDo(req, &out); err != nil {
		return "", 0, err
	}
	if out.AccessToken == "" {
		return "", 0, errors.New("discord: empty access token")
	}
	return out.AccessToken, time.Duration(out.ExpiresIn) * time.Second, nil
}

func (s *Server) discordGet(ctx context.Context, token, path string, out any) error {
	return s.discordGetAs(ctx, "Bearer "+token, path, out)
}

func (s *Server) discordGetAs(ctx context.Context, authorization, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.DiscordAPI+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", authorization)
	return s.discordDo(req, out)
}

type discordStatusError struct{ status int }

func (e discordStatusError) Error() string { return fmt.Sprintf("discord: status %d", e.status) }

func (s *Server) discordDo(req *http.Request, out any) error {
	req.Header.Set("Accept", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return discordStatusError{status: resp.StatusCode}
	}
	return json.Unmarshal(body, out)
}

// checkMembership はギルドのメンバーか、指定のロールを持つかを Discord に問い合わせて確かめる。
// DISCORD_BOT_TOKEN があれば Bot として、なければ利用者のトークンで問い合わせる。
// 条件を満たさなければ errNotMember、利用者のトークンが使えなければ errTokenRejected、
// それ以外（Discord に届かない・回数制限など）は判断できないので、そのままエラーを返す。
func (s *Server) checkMembership(ctx context.Context, userToken, discordID string) error {
	var member struct {
		Roles []string `json:"roles"`
	}
	guild := url.PathEscape(s.cfg.Web.DiscordGuildID)
	var err error
	byBot := s.cfg.Web.DiscordBotToken != ""
	switch {
	case byBot:
		err = s.discordGetAs(ctx, "Bot "+s.cfg.Web.DiscordBotToken, "/guilds/"+guild+"/members/"+url.PathEscape(discordID), &member)
	case userToken == "":
		return errTokenRejected
	default:
		err = s.discordGet(ctx, userToken, "/users/@me/guilds/"+guild+"/member", &member)
	}
	var statusErr discordStatusError
	if errors.As(err, &statusErr) {
		switch {
		case statusErr.status == http.StatusNotFound:
			return errNotMember
		case statusErr.status == http.StatusUnauthorized && !byBot:
			return errTokenRejected
		}
	}
	if err != nil {
		return err
	}
	if len(s.cfg.Web.DiscordRoleIDs) == 0 {
		return nil
	}
	for _, have := range member.Roles {
		if contains(s.cfg.Web.DiscordRoleIDs, have) {
			return nil
		}
	}
	return errNotMember
}

// authorize は Discord の利用者がログインしてよいか（ログインを続けてよいか）を判断する。
// 管理者と DISCORD_ALLOWED_USER_IDS は常に許可し、それ以外はギルド（とロール）の条件で判断する。
// ギルドの指定がなければ、管理者と個別に許可した利用者だけがログインできる。
func (s *Server) authorize(ctx context.Context, userToken, discordID string) error {
	if s.isAdminID(discordID) || contains(s.cfg.Web.AllowedUserIDs, discordID) {
		return nil
	}
	if s.cfg.Web.DiscordGuildID == "" {
		return errNotMember
	}
	return s.checkMembership(ctx, userToken, discordID)
}

// needsUserToken は、操作のたびの確認に利用者の Discord のトークンが必要か（セッションに保存するか）。
func (s *Server) needsUserToken(discordID string) bool {
	return s.cfg.Web.DiscordBotToken == "" && s.cfg.Web.DiscordGuildID != "" &&
		!s.isAdminID(discordID) && !contains(s.cfg.Web.AllowedUserIDs, discordID)
}

// stillAuthorized は、ログイン中の利用者が今もログインの条件を満たすかを確かめる（要求のたびに呼ぶ）。
// 確かめた結果は RecheckInterval の間だけ使い回す。条件を満たさなくなっていれば errNotMember か errTokenRejected。
func (s *Server) stillAuthorized(ctx context.Context, sessionHash string, discordID string, tokenEnc []byte) error {
	if s.isAdminID(discordID) || contains(s.cfg.Web.AllowedUserIDs, discordID) {
		return nil
	}
	if s.cfg.Web.DiscordGuildID == "" {
		return errNotMember
	}
	now := time.Now()
	if ttl := s.cfg.Web.RecheckInterval; ttl > 0 {
		s.authMu.Lock()
		checked, ok := s.authChecked[sessionHash]
		s.authMu.Unlock()
		if ok && now.Sub(checked) < ttl {
			return nil
		}
	}
	token := ""
	if s.cfg.Web.DiscordBotToken == "" {
		if len(tokenEnc) == 0 {
			return errTokenRejected
		}
		var err error
		if token, err = s.box.Open(tokenEnc); err != nil {
			return errTokenRejected
		}
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.checkMembership(checkCtx, token, discordID); err != nil {
		s.authMu.Lock()
		delete(s.authChecked, sessionHash)
		s.authMu.Unlock()
		return err
	}
	if ttl := s.cfg.Web.RecheckInterval; ttl > 0 {
		s.authMu.Lock()
		if len(s.authChecked) > 1000 {
			for k, t := range s.authChecked {
				if now.Sub(t) >= ttl {
					delete(s.authChecked, k)
				}
			}
		}
		s.authChecked[sessionHash] = now
		s.authMu.Unlock()
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}
