package calls

import (
	"context"
	"strings"
	"time"

	"github.com/nemnet-lab/MyVoIP-Server/internal/ari"
	"github.com/nemnet-lab/MyVoIP-Server/internal/store"
)

// 電話に出られないときの処理（中継モード）。
//
// 呼び出しても出られなかった着信と、応答不可時間の着信で、発信者に案内音声を流すか、別の番号へ転送する。
// アプリから見た呼（active）はその前に終わっていて（不在着信などとして履歴に残る）、ここでは発信側のチャネルだけを扱う。

const (
	// StateFallback は案内音声・転送中の発信側チャネルの記録（再起動したときに Reconcile で切るため）
	StateFallback = "fallback"
	// ReasonAway は応答不可時間の着信
	ReasonAway = "away"

	playbackPrefix = "myvoip-ann-"
	// maxForwarding は1つの内線が同時に呼び出す転送先の数。転送先がまた転送して戻ってくる輪を止める
	maxForwarding = 2
	// maxAnnouncement は案内音声の終了通知が届かないときに切るまでの時間（登録できる長さより長くする）
	maxAnnouncement = 3 * time.Minute
)

type fallbackStep int

const (
	stepStarting fallbackStep = iota
	stepForwarding
	stepForwarded
	stepAnnouncing
)

type fallback struct {
	id        string
	extension string
	caller    ari.Channel
	// hangupReason は、何もしないとき・うまくいかなかったときに PBX へ返す理由
	hangupReason   string
	action         store.AnswerAction
	step           fallbackStep
	forwardChannel string
	bridgeID       string
	timer          *time.Timer
	createdAt      time.Time
	// playedDefault は既定の案内音声を試したか
	playedDefault bool
}

func (c *Controller) fallbackEnabled() bool {
	return c.opts.AnnouncementMedia != nil && c.opts.ForwardEndpoint != nil
}

// answerSettings は内線に使う設定を返す。読めなければ、設定がないものとして扱う（着信は止めない）。
func (c *Controller) answerSettings(ctx context.Context, ext store.Extension) store.AnswerSettings {
	if !c.fallbackEnabled() {
		return store.AnswerSettings{}
	}
	s, err := store.EffectiveAnswerSettings(ctx, c.store, ext)
	if err != nil {
		c.log.Error("answer settings not available", "extension", ext.Number, "error", err)
		return store.AnswerSettings{}
	}
	return s
}

// fallbackReason は、出られなかったときの処理をする終了理由か。発信者が切った・サーバーの異常は対象外。
func fallbackReason(reason string) bool {
	switch reason {
	case ReasonTimeout, ReasonDeclined, ReasonBusy, ReasonPaused, ReasonDeviceUnreachable:
		return true
	}
	return false
}

// beginFallbackLocked は発信側のチャネルを引き継ぐ（以後の切断はここで扱う）。続けて startFallback を呼ぶ。
func (c *Controller) beginFallbackLocked(id, extension string, caller ari.Channel, action store.AnswerAction, hangupReason string) *fallback {
	f := &fallback{id: id, extension: extension, caller: caller, action: action, hangupReason: hangupReason, createdAt: time.Now()}
	c.fallbacks[id] = f
	c.fallbackByChannel[caller.ID] = id
	return f
}

// startFallback は案内音声か転送を始める。音声の前の間や ARI の応答を待つので、イベントの処理とは別に動かす。
func (c *Controller) startFallback(f *fallback) {
	c.saveFallback(f, StateFallback)
	c.log.Info("call fallback", "call_id", f.id, "extension", f.extension, "action", string(f.action.Kind))
	switch f.action.Kind {
	case store.ActionForward:
		go c.forward(f)
	case store.ActionAnnounce:
		go c.announce(f)
	default:
		c.endFallback(f, f.hangupReason)
	}
}

// saveFallback は再起動に備えて、扱っているチャネルを記録する（アプリからは見えない）。
func (c *Controller) saveFallback(f *fallback, state string) {
	ctx, cancel := ctxTimeout()
	defer cancel()
	c.mu.Lock()
	if state != StateEnded && c.fallbacks[f.id] != f {
		c.mu.Unlock()
		return // すでに終えた（終了の記録を上書きしない）
	}
	call := store.Call{
		ID: "fb-" + f.id, Extension: f.extension, CallerNumber: f.caller.Caller.Number, State: state,
		CallerChannel: f.caller.ID, DeviceChannel: f.forwardChannel, CreatedAt: f.createdAt, ExpiresAt: f.createdAt,
	}
	c.mu.Unlock()
	if state == StateEnded {
		now := time.Now()
		call.EndedAt = &now
	}
	if err := c.store.SaveCall(ctx, call); err != nil {
		c.log.Error("fallback not recorded", "call_id", f.id, "error", err)
	}
}

// forward は転送先を呼び出す。転送先が応答するまで、発信者には呼出中を返す（応答しない）。
func (c *Controller) forward(f *fallback) {
	ctx, cancel := ctxTimeout()
	defer cancel()
	channelID := "myvoip-fwd-" + f.id
	c.mu.Lock()
	if c.fallbacks[f.id] != f {
		c.mu.Unlock()
		return
	}
	busy := 0
	for _, x := range c.fallbacks {
		if x.extension == f.extension && x.step == stepForwarding {
			busy++
		}
	}
	if busy >= maxForwarding {
		c.mu.Unlock()
		c.log.Warn("too many calls being forwarded; playing the announcement instead", "call_id", f.id, "extension", f.extension)
		c.announce(f)
		return
	}
	f.step = stepForwarding
	f.forwardChannel = channelID
	c.fallbackByChannel[channelID] = f.id
	inStasis := make(chan struct{})
	c.deviceInStasis[channelID] = inStasis
	// 転送先の切断が届かなくても、発信者を待たせ続けない
	f.timer = time.AfterFunc(c.opts.ForwardTimeout+10*time.Second, func() { c.forwardFailed(f, "no result") })
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.deviceInStasis, channelID)
		c.mu.Unlock()
	}()
	c.saveFallback(f, StateFallback)

	_ = c.ari.Ring(ctx, f.caller.ID)
	err := c.ari.CreateChannel(ctx, c.opts.ForwardEndpoint(f.extension, f.action.Number), "forward,"+f.id, channelID)
	if err == nil {
		select {
		case <-inStasis:
		case <-time.After(c.opts.DeviceStasisWait):
		}
		// 転送先に元の発信者を見せる（PBX が内線の番号に置き換えることもある）
		if f.caller.Caller.Number != "" {
			_ = c.setVariableRetry(ctx, channelID, "CALLERID(num)", f.caller.Caller.Number)
		}
		if f.caller.Caller.Name != "" {
			_ = c.ari.SetVariable(ctx, channelID, "CALLERID(name)", f.caller.Caller.Name)
		}
		err = c.ari.Dial(ctx, channelID, f.caller.ID, int(c.opts.ForwardTimeout.Seconds()))
	}
	if err != nil {
		c.forwardFailed(f, err.Error())
	}
}

// forwardFailed は転送先につながらなかったとき、案内音声に切り替える。
func (c *Controller) forwardFailed(f *fallback, cause string) {
	c.mu.Lock()
	if c.fallbacks[f.id] != f || f.step != stepForwarding {
		c.mu.Unlock()
		return
	}
	f.step = stepStarting
	f.timer.Stop()
	channelID := f.forwardChannel
	delete(c.fallbackByChannel, channelID)
	f.forwardChannel = ""
	c.mu.Unlock()
	c.log.Info("forward not answered; playing the announcement", "call_id", f.id, "cause", cause)
	ctx, cancel := ctxTimeout()
	_ = c.ari.Hangup(ctx, channelID, "normal")
	cancel()
	c.announce(f)
}

// forwardAnswered は転送先が応答したとき、発信者とつなぐ。
func (c *Controller) forwardAnswered(f *fallback) {
	c.mu.Lock()
	if c.fallbacks[f.id] != f || f.step != stepForwarding {
		c.mu.Unlock()
		return
	}
	f.step = stepForwarded
	f.timer.Stop()
	f.bridgeID = "myvoip-br-fwd-" + f.id
	bridgeID, channelID := f.bridgeID, f.forwardChannel
	c.mu.Unlock()
	c.log.Info("forward answered", "call_id", f.id)
	ctx, cancel := ctxTimeout()
	defer cancel()
	err := c.ari.Answer(ctx, f.caller.ID)
	if err == nil {
		err = c.ari.CreateBridge(ctx, bridgeID)
	}
	if err == nil {
		err = c.ari.AddToBridge(ctx, bridgeID, f.caller.ID, channelID)
	}
	if err != nil {
		c.log.Error("forward bridge failed", "call_id", f.id, "error", err)
		c.endFallback(f, "congestion")
	}
}

// announce は発信者に応答して案内音声を1回流す。終わったら少し待って切る。
func (c *Controller) announce(f *fallback) {
	c.mu.Lock()
	if c.fallbacks[f.id] != f {
		c.mu.Unlock()
		return
	}
	f.step = stepAnnouncing
	f.timer = time.AfterFunc(maxAnnouncement, func() { c.endFallback(f, "normal") })
	c.mu.Unlock()
	ctx, cancel := ctxTimeout()
	err := c.ari.Answer(ctx, f.caller.ID)
	cancel()
	if err != nil {
		c.log.Warn("announcement: answer failed", "call_id", f.id, "error", err)
		c.endFallback(f, f.hangupReason)
		return
	}
	// 応答した直後は音声の経路ができておらず、冒頭が欠けることがある
	time.Sleep(c.opts.AnnouncementDelay)
	c.playAnnouncement(f, f.action.AnnouncementID)
}

func (c *Controller) playAnnouncement(f *fallback, id string) {
	c.mu.Lock()
	if c.fallbacks[f.id] != f {
		c.mu.Unlock()
		return
	}
	f.playedDefault = id == ""
	playbackID := playbackPrefix + f.id
	if f.playedDefault && f.action.AnnouncementID != "" {
		playbackID += "-default"
	}
	c.mu.Unlock()
	ctx, cancel := ctxTimeout()
	defer cancel()
	if err := c.ari.Play(ctx, f.caller.ID, c.opts.AnnouncementMedia(id), playbackID); err != nil {
		c.log.Warn("announcement playback failed", "call_id", f.id, "announcement_id", id, "error", err)
		c.announcementFailed(f)
	}
}

// announcementFailed は、登録した案内音声を流せなかったら既定の案内音声を流し、それもだめなら切る。
func (c *Controller) announcementFailed(f *fallback) {
	c.mu.Lock()
	retry := c.fallbacks[f.id] == f && !f.playedDefault
	c.mu.Unlock()
	if retry {
		c.playAnnouncement(f, "")
		return
	}
	c.endFallback(f, "normal")
}

// onAnnouncementFinished は案内音声の再生が終わったとき（自分の再生でなければ false）。
func (c *Controller) onAnnouncementFinished(p ari.Playback) bool {
	if !strings.HasPrefix(p.ID, playbackPrefix) {
		return false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(p.ID, playbackPrefix), "-default")
	c.mu.Lock()
	f := c.fallbacks[id]
	c.mu.Unlock()
	switch {
	case f == nil:
	case p.State == "failed":
		c.announcementFailed(f)
	default:
		c.hangupAfterTail(f)
	}
	return true
}

// hangupAfterTail は、最後の音声が相手に届くのを待ってから切る。待つ間に相手が切ったら、そこで終わる。
func (c *Controller) hangupAfterTail(f *fallback) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fallbacks[f.id] != f {
		return
	}
	f.timer.Stop()
	f.timer = time.AfterFunc(c.opts.AnnouncementTail, func() { c.endFallback(f, "normal") })
}

// onFallbackChannelGone は引き継いだ発信側・転送先のチャネルの切断（自分のチャネルでなければ false）。
func (c *Controller) onFallbackChannelGone(channelID string, destroyed bool) bool {
	c.mu.Lock()
	f := c.fallbacks[c.fallbackByChannel[channelID]]
	if f == nil {
		c.mu.Unlock()
		return false
	}
	isForward, step := channelID == f.forwardChannel, f.step
	c.mu.Unlock()
	switch {
	case !isForward || step == stepForwarded:
		c.endFallback(f, "normal")
	case destroyed:
		// 応答する前に切れた（話中・拒否・時間切れ）。案内音声の前の間でイベントの処理を止めない
		go c.forwardFailed(f, "hung up before answer")
	}
	return true
}

// onForwardUp は転送先のチャネルの応答（自分のチャネルでなければ false）。
func (c *Controller) onForwardUp(channelID string) bool {
	c.mu.Lock()
	f := c.fallbacks[c.fallbackByChannel[channelID]]
	isForward := f != nil && f.forwardChannel == channelID
	c.mu.Unlock()
	if isForward {
		c.forwardAnswered(f)
	}
	return isForward
}

// onForwardInStasis は転送先のチャネルが Stasis に入った（作成直後）。発信者がもう切っていれば切る。
func (c *Controller) onForwardInStasis(channelID string) {
	c.mu.Lock()
	_, alive := c.fallbackByChannel[channelID]
	if ch, ok := c.deviceInStasis[channelID]; ok {
		close(ch)
		delete(c.deviceInStasis, channelID)
	}
	c.mu.Unlock()
	if !alive {
		ctx, cancel := ctxTimeout()
		defer cancel()
		_ = c.ari.Hangup(ctx, channelID, "normal")
	}
}

// endFallback は発信側・転送先を切って終える。2回目以降は何もしない。
func (c *Controller) endFallback(f *fallback, reason string) {
	c.mu.Lock()
	if c.fallbacks[f.id] != f {
		c.mu.Unlock()
		return
	}
	delete(c.fallbacks, f.id)
	delete(c.fallbackByChannel, f.caller.ID)
	delete(c.fallbackByChannel, f.forwardChannel)
	if f.timer != nil {
		f.timer.Stop()
	}
	forwardChannel, bridgeID := f.forwardChannel, f.bridgeID
	c.mu.Unlock()

	ctx, cancel := ctxTimeout()
	defer cancel()
	_ = c.ari.Hangup(ctx, f.caller.ID, reason)
	if forwardChannel != "" {
		_ = c.ari.Hangup(ctx, forwardChannel, "normal")
	}
	if bridgeID != "" {
		_ = c.ari.DestroyBridge(ctx, bridgeID)
	}
	c.saveFallback(f, StateEnded)
	c.log.Info("call fallback ended", "call_id", f.id, "reason", reason)
}
