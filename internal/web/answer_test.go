package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nemnet-lab/MyVoIP-Server/internal/store"
)

func answerValues(pairs ...string) url.Values {
	v := url.Values{"ring_seconds": {"25"}}
	for i := 0; i < len(pairs); i += 2 {
		v.Add(pairs[i], pairs[i+1])
	}
	return v
}

func (h *harness) answer(scope store.AnswerScope) store.AnswerSettings {
	h.t.Helper()
	s, err := h.st.GetAnswerSettings(context.Background(), scope)
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

func TestPhoneAndBulkAnswerSettings(t *testing.T) {
	h := newHarness(t, nil)
	alice := h.browser()
	alice.login("alice")
	alice.setPBX("100.64.0.21")
	alice.addPhone("仕事用", "201", "pw")
	line, user := h.phones("alice")[0].Number, h.userByDiscord("alice")

	rec := alice.post("/phones/"+line+"/answer", answerValues("noanswer_action", "forward", "noanswer_number", "090-1234 5678",
		"away_action", "announce", "away0_start", "22:00", "away0_end", "07:00", "away0_day", "1", "away0_day", "5"))
	if rec.Header().Get("Location") != "/?m=answer_saved" {
		t.Fatalf("save -> %d %s", rec.Code, rec.Body.String())
	}
	got := h.answer(store.AnswerScope{Extension: line})
	if got.RingSeconds != 25 || got.NoAnswer.Kind != store.ActionForward || got.NoAnswer.Number != "09012345678" ||
		len(got.Windows) != 1 || got.Windows[0].Start != 1320 || got.Windows[0].End != 420 || len(got.Windows[0].Days) != 2 {
		t.Fatalf("settings = %+v", got)
	}
	page := alice.do(http.MethodGet, "/", nil).Body.String()
	if !strings.Contains(page, "09012345678 へ転送・応答不可時間（月金 22:00〜07:00）は案内音声") || strings.Contains(page, `<fieldset class="all grid" disabled>`) {
		t.Fatal("dashboard does not show the phone's settings")
	}

	// 一括設定を使うと、内線ごとの設定は残るがグレーアウトされ、変えられない
	if rec := alice.post("/answer", answerValues("bulk", "1", "noanswer_action", "announce")); rec.Header().Get("Location") != "/?m=answer_bulk_on" {
		t.Fatalf("bulk -> %d %s", rec.Code, rec.Body.String())
	}
	page = alice.do(http.MethodGet, "/", nil).Body.String()
	if !strings.Contains(page, `<fieldset class="all grid" disabled>`) || !strings.Contains(page, "一括設定を使用中") {
		t.Fatal("phone settings are not disabled while bulk settings are on")
	}
	if rec := alice.post("/phones/"+line+"/answer", answerValues()); rec.Code != http.StatusConflict {
		t.Fatalf("phone settings changed during bulk -> %d", rec.Code)
	}
	e, _ := h.st.GetExtension(context.Background(), line)
	if s, _ := store.EffectiveAnswerSettings(context.Background(), h.st, e); s.NoAnswer.Kind != store.ActionAnnounce {
		t.Fatalf("effective = %+v", s)
	}

	// オフにすると内線ごとの設定に戻り、一括設定の内容も残る（オフのときは入力欄が送られない）
	if rec := alice.post("/answer", nil); rec.Header().Get("Location") != "/?m=answer_bulk_off" {
		t.Fatalf("bulk off -> %d", rec.Code)
	}
	if s, _ := store.EffectiveAnswerSettings(context.Background(), h.st, e); s.NoAnswer.Number != "09012345678" {
		t.Fatalf("effective after bulk off = %+v", s)
	}
	if h.answer(store.AnswerScope{UserID: user.ID}).NoAnswer.Kind != store.ActionAnnounce {
		t.Fatal("bulk settings lost")
	}
}

func TestAnswerSettingsAreValidated(t *testing.T) {
	h := newHarness(t, nil)
	alice := h.browser()
	alice.login("alice")
	alice.setPBX("100.64.0.21")
	alice.addPhone("仕事用", "201", "pw")
	path := "/phones/" + h.phones("alice")[0].Number + "/answer"
	for name, v := range map[string]url.Values{
		"ring too short":     {"ring_seconds": {"5"}},
		"unknown action":     answerValues("noanswer_action", "explode"),
		"no number":          answerValues("noanswer_action", "forward"),
		"dial string":        answerValues("noanswer_action", "forward", "noanswer_number", "300@other"),
		"own number":         answerValues("away_action", "forward", "away_number", "201", "away0_start", "00:00", "away0_end", "00:00", "away0_day", "1"),
		"no hours":           answerValues("away_action", "announce"),
		"no end":             answerValues("away_action", "announce", "away0_start", "09:00", "away0_day", "1"),
		"no days":            answerValues("away_action", "announce", "away0_start", "09:00", "away0_end", "10:00"),
		"bad day":            answerValues("away_action", "announce", "away0_start", "09:00", "away0_end", "10:00", "away0_day", "7"),
		"other announcement": answerValues("noanswer_action", "announce", "noanswer_announcement", "0f8fad5b-d9cb-469f-a165-70867728950e"),
	} {
		if rec := alice.post(path, v); rec.Code != http.StatusBadRequest {
			t.Errorf("%s -> %d", name, rec.Code)
		}
	}
	// 選んだ動作で使わない欄（画面では隠れている）の書きかけでは断らない
	if rec := alice.post(path, answerValues("noanswer_action", "announce", "noanswer_number", "あ", "away0_start", "09:00")); rec.Code != http.StatusSeeOther {
		t.Fatalf("hidden fields -> %d", rec.Code)
	}
}

func TestAnnouncementsArePrivateAndWrittenForAsterisk(t *testing.T) {
	h := newHarness(t, nil)
	alice, bob := h.browser(), h.browser()
	alice.login("alice")
	bob.login("bob")
	for _, b := range []*client{alice, bob} {
		b.setPBX("100.64.0.21")
		b.addPhone("仕事用", "201", "pw")
	}
	if rec := alice.upload("/announcements", "休業のお知らせ", "a.wav", sineWAV(3)); rec.Header().Get("Location") != "/?m=announcement_added" {
		t.Fatalf("upload -> %d %s", rec.Code, rec.Body.String())
	}
	list, _ := h.st.ListAnnouncementsByOwner(context.Background(), h.userByDiscord("alice").ID)
	id, line := list[0].ID, h.phones("alice")[0].Number
	for _, name := range []string{id, "default"} {
		if _, err := os.Stat(filepath.Join(h.relayDir, "announce", name, "guide.wav")); err != nil {
			t.Fatal(err)
		}
		if rec := alice.do(http.MethodGet, "/announcements/"+name+"/audio", nil); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/wav" {
			t.Fatalf("audio %s -> %d", name, rec.Code)
		}
	}
	// 他人は試聴・削除・使用のどれもできない
	if rec := bob.do(http.MethodGet, "/announcements/"+id+"/audio", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("other user's audio -> %d", rec.Code)
	}
	if rec := bob.post("/announcements/"+id+"/delete", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("other user's delete -> %d", rec.Code)
	}
	use := answerValues("noanswer_action", "announce", "noanswer_announcement", id)
	if rec := bob.post("/phones/"+h.phones("bob")[0].Number+"/answer", use); rec.Code != http.StatusBadRequest {
		t.Fatalf("other user's announcement -> %d", rec.Code)
	}
	if rec := bob.post("/phones/"+line+"/answer", answerValues()); rec.Code != http.StatusNotFound {
		t.Fatalf("other user's phone -> %d", rec.Code)
	}
	if strings.Contains(bob.do(http.MethodGet, "/", nil).Body.String(), "休業のお知らせ") {
		t.Fatal("bob's page shows alice's announcement")
	}

	// 消すと、使っていた設定は既定の案内音声に戻り、ファイルも消える
	alice.post("/phones/"+line+"/answer", use)
	if h.answer(store.AnswerScope{Extension: line}).NoAnswer.AnnouncementID != id {
		t.Fatal("announcement not assigned")
	}
	if rec := alice.post("/announcements/"+id+"/delete", nil); rec.Header().Get("Location") != "/?m=announcement_deleted" {
		t.Fatalf("delete -> %d", rec.Code)
	}
	if a := h.answer(store.AnswerScope{Extension: line}).NoAnswer; a.Kind != store.ActionAnnounce || a.AnnouncementID != "" {
		t.Fatalf("after delete: %+v", a)
	}
	if _, err := os.Stat(filepath.Join(h.relayDir, "announce", id)); !os.IsNotExist(err) {
		t.Fatal("deleted announcement file remains")
	}
}
