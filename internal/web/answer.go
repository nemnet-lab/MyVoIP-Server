package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nemnet-lab/MyVoIP-Server/internal/audio"
	"github.com/nemnet-lab/MyVoIP-Server/internal/secret"
	"github.com/nemnet-lab/MyVoIP-Server/internal/store"
)

// --- 電話に出られないとき（案内音声・転送・応答不可時間）

const (
	// maxAnnouncements は利用者1人が登録できる案内音声の数、maxAnnouncementLength は1つの長さの上限
	//（長さは calls の maxAnnouncement より短くする）
	maxAnnouncements      = 5
	maxAnnouncementLength = 2 * time.Minute
	// awayRows は1つの設定に指定できる応答不可時間の数
	awayRows = 3
	// minRingSeconds / maxRingSeconds は呼び出す秒数の範囲（呼制御と同じ）
	minRingSeconds = 15
	maxRingSeconds = 60
)

// forwardNumber は転送先に使える番号。中継用 Asterisk の発呼先にそのまま入るので、ダイヤルの文字だけにする。
var forwardNumber = regexp.MustCompile(`^\+?[0-9*#]{1,31}$`)

var weekdays = [7]string{"日", "月", "火", "水", "木", "金", "土"}

// weekdayOrder は画面に並べる順（月曜から）。
var weekdayOrder = [7]int{1, 2, 3, 4, 5, 6, 0}

type dayView struct {
	Value   int
	Label   string
	Checked bool
}

type awayRowView struct {
	Index      int
	Start, End string
	Days       []dayView
}

type announcementView struct {
	mohView
	// Default は既定の案内音声（消せない）
	Default bool
}

// answerForm は設定の入力欄（内線ごと・一括設定で同じものを使う）。
type answerForm struct {
	Settings      store.AnswerSettings
	RingSeconds   int
	Rows          []awayRowView
	Announcements []announcementView
	Summary       string
}

func clockText(minutes int) string { return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60) }

func newAnswerForm(s store.AnswerSettings, defaultRing int, announcements []announcementView) *answerForm {
	f := &answerForm{Settings: s, RingSeconds: s.RingSeconds, Announcements: announcements, Summary: answerSummary(s)}
	if f.RingSeconds == 0 {
		f.RingSeconds = min(max(defaultRing, minRingSeconds), maxRingSeconds)
	}
	for i := 0; i < awayRows; i++ {
		row := awayRowView{Index: i}
		var w store.AwayWindow
		if i < len(s.Windows) {
			w = s.Windows[i]
			row.Start, row.End = clockText(w.Start), clockText(w.End)
		}
		for _, d := range weekdayOrder {
			day := dayView{Value: d, Label: weekdays[d]}
			for _, on := range w.Days {
				day.Checked = day.Checked || on == d
			}
			row.Days = append(row.Days, day)
		}
		f.Rows = append(f.Rows, row)
	}
	return f
}

func actionText(a store.AnswerAction) string {
	switch a.Kind {
	case store.ActionAnnounce:
		return "案内音声"
	case store.ActionForward:
		return a.Number + " へ転送"
	}
	return "何もしない"
}

// answerSummary は設定を1行で表す（一覧と操作の記録に出す）。
func answerSummary(s store.AnswerSettings) string {
	text := actionText(s.NoAnswer)
	if s.Away.Kind != store.ActionNone && len(s.Windows) > 0 {
		var times []string
		for _, w := range s.Windows {
			times = append(times, daysText(w.Days)+" "+clockText(w.Start)+"〜"+clockText(w.End))
		}
		text += "・応答不可時間（" + strings.Join(times, "、") + "）は" + actionText(s.Away)
	}
	return text
}

func daysText(days []int) string {
	if len(days) == 7 {
		return "毎日"
	}
	on := map[int]bool{}
	for _, d := range days {
		on[d] = true
	}
	var sb strings.Builder
	for _, d := range weekdayOrder {
		if on[d] {
			sb.WriteString(weekdays[d])
		}
	}
	return sb.String()
}

// parseClock は "HH:MM" を 0 時からの分にする。
func parseClock(v string) (int, bool) {
	t, err := time.Parse("15:04", v)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// readAnswerAction は動作の入力を読む（prefix は noanswer / away）。案内音声は持ち主のものだけを受け付ける。
func (s *Server) readAnswerAction(r *http.Request, subject store.User, prefix string) (store.AnswerAction, string) {
	a := store.AnswerAction{
		Kind:           store.ActionKind(r.PostFormValue(prefix + "_action")),
		AnnouncementID: r.PostFormValue(prefix + "_announcement"),
		// 見やすさのための空白とハイフンは取り除く
		Number: strings.NewReplacer(" ", "", "　", "", "-", "").Replace(r.PostFormValue(prefix + "_number")),
	}
	switch a.Kind {
	case store.ActionNone, store.ActionAnnounce, store.ActionForward:
	default:
		return a, "動作を選んでください。"
	}
	if a.Number == "" && a.Kind == store.ActionForward {
		return a, "転送先の番号を入力してください。"
	}
	if !forwardNumber.MatchString(a.Number) {
		if a.Kind != store.ActionForward {
			a.Number = "" // 画面では隠れている欄なので、断らずに捨てる
			return s.checkAnnouncement(r, subject, a)
		}
		return a, "転送先の番号には、数字と * # と先頭の + だけを使えます（32文字まで）。"
	}
	return s.checkAnnouncement(r, subject, a)
}

func (s *Server) checkAnnouncement(r *http.Request, subject store.User, a store.AnswerAction) (store.AnswerAction, string) {
	if a.AnnouncementID != "" {
		if _, ok := s.ownedAnnouncement(r.Context(), subject, a.AnnouncementID); !ok {
			return a, "この案内音声は見つかりません。"
		}
	}
	return a, ""
}

// readAnswerForm は設定の入力を読む。own は自分自身への転送を断るための、対象の内線の番号。
func (s *Server) readAnswerForm(r *http.Request, subject store.User, own map[string]bool) (store.AnswerSettings, string) {
	var out store.AnswerSettings
	var problem string
	n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("ring_seconds")))
	if err != nil || n < minRingSeconds || n > maxRingSeconds {
		return out, fmt.Sprintf("呼び出す秒数は %d〜%d で入力してください。", minRingSeconds, maxRingSeconds)
	}
	out.RingSeconds = n
	if out.NoAnswer, problem = s.readAnswerAction(r, subject, "noanswer"); problem != "" {
		return out, "出られなかったとき：" + problem
	}
	if out.Away, problem = s.readAnswerAction(r, subject, "away"); problem != "" {
		return out, "応答不可時間：" + problem
	}
	for _, a := range []store.AnswerAction{out.NoAnswer, out.Away} {
		if a.Kind == store.ActionForward && own[a.Number] {
			return out, "転送先に、この設定を使う内線の番号（" + a.Number + "）は指定できません。"
		}
	}
	for i := 0; i < awayRows; i++ {
		prefix := fmt.Sprintf("away%d_", i)
		start, end, days := r.PostFormValue(prefix+"start"), r.PostFormValue(prefix+"end"), r.PostForm[prefix+"day"]
		if start == "" && end == "" {
			continue // 使わない行
		}
		if out.Away.Kind == store.ActionNone && (start == "" || end == "" || len(days) == 0) {
			continue // 画面では隠れている欄なので、書きかけは断らずに捨てる
		}
		var w store.AwayWindow
		var ok1, ok2 bool
		w.Start, ok1 = parseClock(start)
		w.End, ok2 = parseClock(end)
		if !ok1 || !ok2 {
			return out, "応答不可時間は、開始と終了の両方の時刻を入力してください。"
		}
		seen := map[int]bool{}
		for _, v := range days {
			d, err := strconv.Atoi(v)
			if err != nil || d < 0 || d > 6 {
				return out, "応答不可時間の曜日が正しくありません。"
			}
			if !seen[d] {
				seen[d] = true
				w.Days = append(w.Days, d)
			}
		}
		if len(w.Days) == 0 {
			return out, "応答不可時間の曜日を選んでください。"
		}
		out.Windows = append(out.Windows, w)
	}
	if out.Away.Kind != store.ActionNone && len(out.Windows) == 0 {
		return out, "応答不可時間の時刻と曜日を入力してください（使わないときは、動作を「使わない」にしてください）。"
	}
	return out, ""
}

func ownNumbers(exts ...store.Extension) map[string]bool {
	own := map[string]bool{}
	for _, e := range exts {
		own[displayNumber(e)], own[e.SIPUsername] = true, true
	}
	return own
}

// savePhoneAnswer は内線ごとの設定を保存する。一括設定を使っているあいだは変えられない。
func (s *Server) savePhoneAnswer(w http.ResponseWriter, r *http.Request, rc *reqCtx, subject store.User, base string) {
	ctx := r.Context()
	e, ok := s.ownedExtension(ctx, subject, r.PathValue("number"))
	if !ok || !s.cfg.Relay {
		s.message(w, http.StatusNotFound, rc, "見つかりません", "この iPhone は見つかりません。")
		return
	}
	if subject.AnswerBulk {
		s.message(w, http.StatusConflict, rc, "保存できません", "一括設定を使っているため、内線ごとの設定は変えられません。先に一括設定をオフにしてください。")
		return
	}
	settings, problem := s.readAnswerForm(r, subject, ownNumbers(e))
	if problem != "" {
		s.message(w, http.StatusBadRequest, rc, "保存できません", problem)
		return
	}
	if err := s.store.SaveAnswerSettings(ctx, store.AnswerScope{Extension: e.Number}, settings); err != nil {
		s.log.Error("web: save answer settings", "line", e.Number, "error", err)
		s.message(w, http.StatusInternalServerError, rc, "エラー", "保存できませんでした。")
		return
	}
	s.log.Info("web: answer settings saved", "user_id", subject.ID, "line", e.Number, "noanswer", string(settings.NoAnswer.Kind), "away", string(settings.Away.Kind), "actor", rc.user.ID)
	s.audit(ctx, subject.ID, rc.user.ID, "answer_changed", fmt.Sprintf("%s（内線 %s）→ %s", e.Label, displayNumber(e), answerSummary(settings)))
	http.Redirect(w, r, backTo(base, "answer_saved", true), http.StatusSeeOther)
}

// saveBulkAnswer は一括設定を保存する。オフにするときは、一括設定の内容も内線ごとの設定もそのまま残す。
func (s *Server) saveBulkAnswer(w http.ResponseWriter, r *http.Request, rc *reqCtx, subject store.User, base string) {
	ctx := r.Context()
	if !s.cfg.Relay {
		http.NotFound(w, r)
		return
	}
	bulk := r.PostFormValue("bulk") == "1"
	detail, notice := "使わない", "answer_bulk_off"
	if bulk {
		exts, err := s.store.ListExtensionsByOwner(ctx, subject.ID)
		if err != nil {
			s.message(w, http.StatusInternalServerError, rc, "エラー", "保存できませんでした。")
			return
		}
		settings, problem := s.readAnswerForm(r, subject, ownNumbers(exts...))
		if problem != "" {
			s.message(w, http.StatusBadRequest, rc, "保存できません", problem)
			return
		}
		if err := s.store.SaveAnswerSettings(ctx, store.AnswerScope{UserID: subject.ID}, settings); err != nil {
			s.log.Error("web: save bulk answer settings", "user_id", subject.ID, "error", err)
			s.message(w, http.StatusInternalServerError, rc, "エラー", "保存できませんでした。")
			return
		}
		detail, notice = answerSummary(settings), "answer_bulk_on"
	}
	if err := s.store.SetUserAnswerBulk(ctx, subject.ID, bulk); err != nil {
		s.log.Error("web: set answer bulk", "user_id", subject.ID, "error", err)
		s.message(w, http.StatusInternalServerError, rc, "エラー", "保存できませんでした。")
		return
	}
	s.log.Info("web: bulk answer settings saved", "user_id", subject.ID, "bulk", bulk, "actor", rc.user.ID)
	s.audit(ctx, subject.ID, rc.user.ID, "answer_bulk_changed", detail)
	http.Redirect(w, r, backTo(base, notice, true), http.StatusSeeOther)
}

// --- 案内音声

// ownedAnnouncement は subject の案内音声だけを返す（他人の案内音声は存在しないものとして扱う）。
func (s *Server) ownedAnnouncement(ctx context.Context, subject store.User, id string) (store.MOHFile, bool) {
	f, err := s.store.GetAnnouncement(ctx, id)
	if err != nil || f.OwnerUserID != subject.ID {
		return store.MOHFile{}, false
	}
	return f, true
}

// readAudioUpload はアップロードされた音声を変換する。受け付けられなければ、画面に出す理由を返す。
func readAudioUpload(r *http.Request, limit time.Duration, kind string) (converted []byte, duration time.Duration, name, problem string) {
	file, header, err := r.FormFile("file")
	if err != nil {
		return nil, 0, "", kind + "のファイル（WAV または MP3、20MB まで）を選んでください。"
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxUploadBytes+1))
	if err != nil || len(data) > maxUploadBytes {
		return nil, 0, "", "ファイルが大きすぎます。20MB までのファイルを選んでください。"
	}
	converted, duration, err = audio.Convert(data, limit)
	switch {
	case errors.Is(err, audio.ErrTooLong):
		return nil, 0, "", fmt.Sprintf("%sは %d 分までの長さにしてください。", kind, int(limit/time.Minute))
	case errors.Is(err, audio.ErrTooShort):
		return nil, 0, "", "1秒以上の音声を選んでください。"
	case err != nil:
		return nil, 0, "", "このファイルは読み込めません。WAV または MP3 のファイルを選んでください（M4A・AAC などは WAV か MP3 に変換してください）。"
	}
	name = strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		name = strings.TrimSuffix(header.Filename, filepath.Ext(header.Filename))
	}
	return converted, duration, cleanName(name, kind), ""
}

func (s *Server) uploadAnnouncement(w http.ResponseWriter, r *http.Request, rc *reqCtx, subject store.User, base string) {
	ctx := r.Context()
	if !s.cfg.Relay {
		http.NotFound(w, r)
		return
	}
	converted, duration, name, problem := readAudioUpload(r, maxAnnouncementLength, "案内音声")
	if problem != "" {
		s.message(w, http.StatusBadRequest, rc, "追加できません", problem)
		return
	}
	f := store.MOHFile{ID: secret.NewID(), OwnerUserID: subject.ID, Name: name, DurationMS: int(duration / time.Millisecond), Data: converted}
	if err := s.store.CreateAnnouncement(ctx, f, maxAnnouncements); err != nil {
		if errors.Is(err, store.ErrLimit) {
			s.message(w, http.StatusConflict, rc, "追加できません", fmt.Sprintf("案内音声は %d 個まで登録できます。使わない案内音声を削除してから追加してください。", maxAnnouncements))
			return
		}
		s.log.Error("web: create announcement", "error", err)
		s.message(w, http.StatusInternalServerError, rc, "エラー", "案内音声を追加できませんでした。")
		return
	}
	// 利用者が付けた名前・元のファイル名はログに出さない
	s.log.Info("web: announcement added", "user_id", subject.ID, "announcement_id", f.ID, "duration_ms", f.DurationMS, "actor", rc.user.ID)
	s.audit(ctx, subject.ID, rc.user.ID, "announcement_added", name)
	ok := s.applyRelay(ctx)
	http.Redirect(w, r, backTo(base, "announcement_added", ok), http.StatusSeeOther)
}

func (s *Server) deleteAnnouncement(w http.ResponseWriter, r *http.Request, rc *reqCtx, subject store.User, base string) {
	ctx := r.Context()
	f, ok := s.ownedAnnouncement(ctx, subject, r.PathValue("id"))
	if !ok {
		s.message(w, http.StatusNotFound, rc, "見つかりません", "この案内音声は見つかりません。")
		return
	}
	if err := s.store.DeleteAnnouncement(ctx, f.ID); err != nil {
		s.message(w, http.StatusInternalServerError, rc, "エラー", "案内音声を削除できませんでした。")
		return
	}
	s.log.Info("web: announcement deleted", "user_id", subject.ID, "announcement_id", f.ID, "actor", rc.user.ID)
	s.audit(ctx, subject.ID, rc.user.ID, "announcement_deleted", f.Name)
	ok = s.applyRelay(ctx)
	http.Redirect(w, r, backTo(base, "announcement_deleted", ok), http.StatusSeeOther)
}

// announcementAudio は案内音声を試聴用に返す。登録した音声は持ち主本人だけ、既定の案内音声は誰でも聞ける。
func (s *Server) announcementAudio(w http.ResponseWriter, r *http.Request, rc *reqCtx) {
	ctx := r.Context()
	id := r.PathValue("id")
	data, modified := audio.DefaultAnnouncement, time.Time{}
	if id != "default" {
		f, ok := s.ownedAnnouncement(ctx, rc.user, id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		var err error
		if data, err = s.store.GetAnnouncementData(ctx, f.ID); err != nil {
			http.NotFound(w, r)
			return
		}
		modified = f.CreatedAt
	}
	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "", modified, bytes.NewReader(data))
}

// fillAnswer は画面の「電話に出られないとき」の部分を用意する。
func (s *Server) fillAnswer(ctx context.Context, data *dashboardData, subject store.User, exts []store.Extension) error {
	files, err := s.store.ListAnnouncementsByOwner(ctx, subject.ID)
	if err != nil {
		return err
	}
	bulk, err := s.store.GetAnswerSettings(ctx, store.AnswerScope{UserID: subject.ID})
	if err != nil {
		return err
	}
	perPhone := make([]store.AnswerSettings, len(exts))
	for i, e := range exts {
		if perPhone[i], err = s.store.GetAnswerSettings(ctx, store.AnswerScope{Extension: e.Number}); err != nil {
			return err
		}
	}
	uses := func(a store.AnswerSettings, id string) bool {
		return a.NoAnswer.Kind != store.ActionNone && a.NoAnswer.AnnouncementID == id || a.Away.Kind != store.ActionNone && a.Away.AnnouncementID == id
	}
	length := audio.Duration(audio.DefaultAnnouncement)
	list := []announcementView{{Default: true, mohView: mohView{Name: "既定の案内音声", Duration: formatDuration(int(length / time.Millisecond))}}}
	for _, f := range files {
		list = append(list, announcementView{mohView: mohView{ID: f.ID, Name: f.Name, Duration: formatDuration(f.DurationMS)}})
	}
	for i := range list {
		if subject.AnswerBulk {
			if uses(bulk, list[i].ID) {
				list[i].UsedBy = []string{"すべて（一括設定）"}
			}
			continue
		}
		for j, e := range exts {
			if uses(perPhone[j], list[i].ID) {
				list[i].UsedBy = append(list[i].UsedBy, e.Label)
			}
		}
	}
	data.AnswerBulk, data.Announcements = subject.AnswerBulk, list
	data.AnnouncementMax, data.AnnouncementMaxMin = maxAnnouncements, int(maxAnnouncementLength/time.Minute)
	data.AnswerForm = newAnswerForm(bulk, 30, list)
	for i, e := range exts {
		data.Phones[i].Answer = newAnswerForm(perPhone[i], e.RingTimeoutSeconds, list)
	}
	return nil
}
