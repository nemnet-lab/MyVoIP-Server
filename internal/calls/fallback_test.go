package calls

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nemnet-lab/MyVoIP-Server/internal/ari"
	"github.com/nemnet-lab/MyVoIP-Server/internal/store"
)

const lineID = "201"

// newFallbackFixture は案内音声・転送を使える構成で、利用者 u-1 の内線 201 を用意する。
func newFallbackFixture(t *testing.T, s store.AnswerSettings) *fixture {
	t.Helper()
	f := newFixture(t, 30*time.Second)
	ctx := context.Background()
	o := &f.ctrl.opts
	o.AnnouncementMedia = func(id string) string { return "sound:guide-" + id }
	o.ForwardEndpoint = func(ext, number string) string { return "PJSIP/" + number + "@up-" + ext }
	o.AnnouncementDelay = time.Millisecond
	o.AnnouncementTail = time.Millisecond
	if _, err := f.store.UpsertDiscordUser(ctx, store.User{ID: "u-1", DiscordID: "d1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AssignExtension(ctx, lineID, "u-1", "iPhone", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a-1", "a-2"} {
		if err := f.store.CreateAnnouncement(ctx, store.MOHFile{ID: id, OwnerUserID: "u-1", Name: id}, 5); err != nil {
			t.Fatal(err)
		}
	}
	f.save(store.AnswerScope{Extension: lineID}, s)
	return f
}

func (f *fixture) save(scope store.AnswerScope, s store.AnswerSettings) {
	f.t.Helper()
	if err := f.store.SaveAnswerSettings(context.Background(), scope, s); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) call(ch string) {
	f.ctrl.HandleEvent(ari.Event{Type: "StasisStart", Args: []string{lineID}, Channel: &ari.Channel{ID: ch, Caller: ari.Caller{Number: "0312345678", Name: "代表"}}})
}

func (f *fixture) gone(ch string, cause int) {
	f.ctrl.HandleEvent(ari.Event{Type: "ChannelDestroyed", Cause: cause, Channel: &ari.Channel{ID: ch}})
}

func (f *fixture) finished(state string, prefix string) {
	f.t.Helper()
	id := f.op(prefix)
	f.ctrl.HandleEvent(ari.Event{Type: "PlaybackFinished", Playback: &ari.Playback{ID: id[strings.LastIndex(id, " ")+1:], State: state}})
}

// op は prefix で始まる最後の操作を待って返す。
func (f *fixture) op(prefix string) string {
	f.t.Helper()
	waitFor(f.t, func() bool { return f.ari.has(prefix) })
	f.ari.mu.Lock()
	defer f.ari.mu.Unlock()
	for i := len(f.ari.ops) - 1; i >= 0; i-- {
		if strings.HasPrefix(f.ari.ops[i], prefix) {
			return f.ari.ops[i]
		}
	}
	return ""
}

func (f *fixture) idle() {
	f.t.Helper()
	waitFor(f.t, func() bool {
		f.ctrl.mu.Lock()
		defer f.ctrl.mu.Unlock()
		calls, _ := f.store.ListUnfinishedCalls(context.Background())
		return len(f.ctrl.fallbacks) == 0 && len(f.ctrl.fallbackByChannel) == 0 && len(calls) == 0
	})
}

var (
	announce = store.AnswerAction{Kind: store.ActionAnnounce}
	forward  = store.AnswerAction{Kind: store.ActionForward, Number: "300", AnnouncementID: "a-1"}
	allWeek  = []store.AwayWindow{{Days: []int{0, 1, 2, 3, 4, 5, 6}}}
)

func TestDeclinedCallHearsAnnouncement(t *testing.T) {
	f := newFallbackFixture(t, store.AnswerSettings{NoAnswer: announce})
	id := f.incoming("c-1")
	if _, err := f.ctrl.Decline(context.Background(), "d-1", id, "declined"); err != nil {
		t.Fatal(err)
	}
	f.op("play c-1 sound:guide- ")
	if !f.ari.has("answer c-1") || f.ari.has("hangup c-1") {
		t.Fatalf("ops=%v", f.ari.ops)
	}
	// アプリから見た呼は終わっていて、次の着信を受けられる
	if f.status(id).State != StateEnded || f.ctrl.DeviceBusy("d-1") {
		t.Fatal("the call must be over for the app")
	}
	f.finished("done", "play c-1")
	f.op("hangup c-1 normal")
	f.idle()
	if h, _ := f.store.ListHistory(context.Background(), lineID, 0, 10); len(h) != 1 || h[0].Result != "declined" {
		t.Fatalf("history=%+v", h)
	}
}

func TestEveryUnansweredReasonHearsAnnouncement(t *testing.T) {
	ctx := context.Background()
	for name, run := range map[string]func(*fixture){
		"timeout": func(f *fixture) { f.ctrl.onTimeout(f.incoming("c")) },
		"busy":    func(f *fixture) { f.incoming("first"); f.call("c") },
		"paused":  func(f *fixture) { _ = f.store.SetDeviceEnabled(ctx, "d-1", false); f.call("c") },
		"no push token": func(f *fixture) {
			_ = f.store.UpdateDevicePush(ctx, "d-1", "", "", "sandbox")
			f.call("c")
		},
		"no device": func(f *fixture) { _ = f.store.RevokeDevice(ctx, "d-1", time.Now()); f.call("c") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, store.AnswerSettings{NoAnswer: announce})
			run(f)
			f.op("play c sound:guide- ")
		})
	}
}

func TestCallerHangupStopsAnnouncementAndCancelHasNone(t *testing.T) {
	f := newFallbackFixture(t, store.AnswerSettings{NoAnswer: announce})
	f.ctrl.onTimeout(f.incoming("c-1"))
	f.op("play c-1")
	f.gone("c-1", 16)
	f.idle()
	// 発信者が切った着信では、案内も転送もしない
	f.incoming("c-2")
	f.gone("c-2", 16)
	f.idle()
	if f.ari.has("answer c-2") {
		t.Fatal("cancelled call was answered")
	}
}

// 最後の音声が届く前に切らないよう、再生が終わってから間を置いて切る
func TestHangupWaitsAfterAnnouncement(t *testing.T) {
	f := newFallbackFixture(t, store.AnswerSettings{NoAnswer: announce})
	const tail = 200 * time.Millisecond
	f.ctrl.opts.AnnouncementTail = tail
	f.ctrl.onTimeout(f.incoming("c-1"))
	f.op("play c-1")
	start := time.Now()
	f.finished("done", "play c-1")
	f.op("hangup c-1 normal")
	if d := time.Since(start); d < tail {
		t.Fatalf("hung up after %v", d)
	}
	f.idle()
	// 待つ間に相手が切ったら、待たずに終わる
	f.ctrl.opts.AnnouncementTail = time.Hour
	f.ctrl.onTimeout(f.incoming("c-2"))
	f.op("play c-2")
	f.finished("done", "play c-2")
	f.gone("c-2", 16)
	f.idle()
}

func TestBrokenAnnouncementFallsBackToDefault(t *testing.T) {
	f := newFallbackFixture(t, store.AnswerSettings{NoAnswer: store.AnswerAction{Kind: store.ActionAnnounce, AnnouncementID: "a-1"}})
	f.ctrl.onTimeout(f.incoming("c-1"))
	f.finished("failed", "play c-1 sound:guide-a-1")
	f.finished("failed", "play c-1 sound:guide- ")
	f.op("hangup c-1 normal")
	f.idle()
}

func TestForwardConnectsCallerToNumber(t *testing.T) {
	f := newFallbackFixture(t, store.AnswerSettings{NoAnswer: forward})
	f.ctrl.onTimeout(f.incoming("c-1"))
	op := strings.Fields(f.op("dial myvoip-fwd-"))
	ch := op[1]
	if !f.ari.has("create PJSIP/300@up-201 forward,") || !f.ari.has("var "+ch+" CALLERID(num)=0312345678") {
		t.Fatalf("ops=%v", f.ari.ops)
	}
	// 転送先のチャネルの StasisStart を、新しい着信として扱わない。応答するまで発信者には応答しない
	f.ctrl.HandleEvent(ari.Event{Type: "StasisStart", Args: []string{"forward", "x"}, Channel: &ari.Channel{ID: ch}})
	if f.ari.has("answer c-1") || f.ari.has("hangup "+ch) {
		t.Fatalf("ops=%v", f.ari.ops)
	}
	f.ctrl.HandleEvent(ari.Event{Type: "ChannelStateChange", Channel: &ari.Channel{ID: ch, State: "Up"}})
	f.ctrl.HandleEvent(ari.Event{Type: "Dial", DialStatus: "ANSWER", Peer: &ari.Channel{ID: ch}})
	if op := f.op("add myvoip-br-fwd-"); !strings.HasSuffix(op, " c-1,"+ch) || !f.ari.has("answer c-1") {
		t.Fatalf("ops=%v", f.ari.ops)
	}
	// 転送先が切ったら発信者も切る
	f.gone(ch, 16)
	f.op("hangup c-1 normal")
	f.op("destroy myvoip-br-fwd-")
	f.idle()
	if f.ari.has("play c-1") {
		t.Fatal("announcement after a forwarded call")
	}
}

func TestUnansweredForwardHearsAnnouncement(t *testing.T) {
	f := newFallbackFixture(t, store.AnswerSettings{NoAnswer: forward})
	f.ctrl.onTimeout(f.incoming("c-1"))
	ch := strings.Fields(f.op("dial myvoip-fwd-"))[1]
	f.gone(ch, 17)
	f.finished("done", "play c-1 sound:guide-a-1")
	f.op("hangup c-1 normal")
	f.idle()

	// 発呼できないとき
	f.ari.failDial = true
	f.ctrl.onTimeout(f.incoming("c-2"))
	f.op("play c-2 sound:guide-a-1")
}

func TestForwardLoopStops(t *testing.T) {
	f := newFallbackFixture(t, store.AnswerSettings{Away: forward, Windows: allWeek})
	f.call("c-1")
	f.op("dial myvoip-fwd-")
	f.call("c-2")
	waitFor(t, func() bool {
		f.ctrl.mu.Lock()
		defer f.ctrl.mu.Unlock()
		n := 0
		for _, x := range f.ctrl.fallbacks {
			if x.step == stepForwarding {
				n++
			}
		}
		return n == maxForwarding
	})
	f.call("c-3")
	f.op("play c-3 sound:guide-a-1")
}

func TestAwayHoursDoNotRingTheDevice(t *testing.T) {
	now := time.Date(2027, 1, 4, 12, 30, 0, 0, time.Local) // 月曜
	f := newFallbackFixture(t, store.AnswerSettings{
		Away: store.AnswerAction{Kind: store.ActionAnnounce, AnnouncementID: "a-2"}, Windows: []store.AwayWindow{{Days: []int{1}, Start: 720, End: 780}},
	})
	f.ctrl.opts.Now = func() time.Time { return now }
	f.call("c-1")
	f.op("play c-1 sound:guide-a-2")
	if len(f.push.voip) != 0 || len(f.push.alerts) != 0 {
		t.Fatal("pushed during away hours")
	}
	if h, _ := f.store.ListHistory(context.Background(), lineID, 0, 10); len(h) != 1 || h[0].Result != "missed" || h[0].Detail != "応答不可時間" {
		t.Fatalf("history=%+v", h)
	}
	now = now.Add(time.Hour)
	f.incoming("c-2")
}

func TestBulkSettingsReplacePhoneSettings(t *testing.T) {
	ctx := context.Background()
	f := newFallbackFixture(t, store.AnswerSettings{RingSeconds: 20})
	f.save(store.AnswerScope{UserID: "u-1"}, store.AnswerSettings{RingSeconds: 40, NoAnswer: announce})
	seconds := func(ch string) float64 {
		c, _ := f.store.GetCall(ctx, f.incoming(ch))
		return c.ExpiresAt.Sub(c.CreatedAt).Seconds()
	}
	if s := seconds("c-1"); s != 20 {
		t.Fatalf("ring = %v", s)
	}
	f.gone("c-1", 16)
	if err := f.store.SetUserAnswerBulk(ctx, "u-1", true); err != nil {
		t.Fatal(err)
	}
	if s := seconds("c-2"); s != 40 {
		t.Fatalf("bulk ring = %v", s)
	}
	f.call("c-3") // 通話中
	f.op("play c-3 sound:guide- ")
}

func TestReconcileEndsOrphanedFallback(t *testing.T) {
	f := newFallbackFixture(t, store.AnswerSettings{NoAnswer: forward})
	f.ctrl.onTimeout(f.incoming("c-1"))
	ch := strings.Fields(f.op("dial myvoip-fwd-"))[1]
	before, _ := f.store.ListHistory(context.Background(), lineID, 0, 10)
	// 再起動した（新しい Controller が DB から知る）
	restarted := New(f.store, f.ari, f.push, f.ctrl.log, f.ctrl.opts)
	restarted.Reconcile(context.Background())
	if !f.ari.has("hangup c-1") || !f.ari.has("hangup "+ch) {
		t.Fatalf("ops=%v", f.ari.ops)
	}
	after, _ := f.store.ListHistory(context.Background(), lineID, 0, 10)
	if calls, _ := f.store.ListUnfinishedCalls(context.Background()); len(calls) != 0 || len(after) != len(before) {
		t.Fatalf("unfinished=%v history %d -> %d", calls, len(before), len(after))
	}
}
