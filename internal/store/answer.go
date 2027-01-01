package store

import (
	"context"
	"time"
)

// ActionKind は電話に出られないときの動作。
type ActionKind string

const (
	// ActionNone は何もしない（PBX に不応答・話中を返す。案内音声の機能がないときと同じ）
	ActionNone ActionKind = ""
	// ActionAnnounce は発信者に案内音声を流して切る
	ActionAnnounce ActionKind = "announce"
	// ActionForward は別の番号へ転送する（つながらなければ案内音声を流す）
	ActionForward ActionKind = "forward"
)

// AnswerAction は動作と、その転送先・案内音声。
type AnswerAction struct {
	Kind ActionKind
	// Number は転送先（利用者の PBX から見た番号）
	Number string
	// AnnouncementID は流す案内音声（空なら既定の案内音声）
	AnnouncementID string
}

// AwayWindow は応答不可時間の1つの時間帯。Start・End は 0 時からの分（サーバーのタイムゾーン）。
// End が Start 以前なら翌日の End まで（同じなら24時間）。Days は開始する曜日（0: 日曜 〜 6: 土曜）。
type AwayWindow struct {
	Days  []int `json:"days"`
	Start int   `json:"start"`
	End   int   `json:"end"`
}

func (w AwayWindow) on(day time.Weekday) bool {
	for _, d := range w.Days {
		if d == int(day) {
			return true
		}
	}
	return false
}

// Contains は t がこの時間帯に入るか。
func (w AwayWindow) Contains(t time.Time) bool {
	minute := t.Hour()*60 + t.Minute()
	today, yesterday := t.Weekday(), (t.Weekday()+6)%7
	if w.Start < w.End {
		return w.on(today) && minute >= w.Start && minute < w.End
	}
	return w.on(today) && minute >= w.Start || w.on(yesterday) && minute < w.End
}

// AnswerSettings は電話に出られないときの設定（内線ごと、または利用者の一括設定）。
type AnswerSettings struct {
	// RingSeconds は iPhone を呼び出す秒数（0 なら内線の呼出秒数）
	RingSeconds int
	// NoAnswer は呼び出しても出られなかったとき（時間切れ・拒否・通話中・着信停止中・端末に届かない）の動作
	NoAnswer AnswerAction
	// Away は応答不可時間（Windows）の動作。iPhone は呼び出さない
	Away    AnswerAction
	Windows []AwayWindow
}

// AwayAt は t が応答不可時間か。
func (s AnswerSettings) AwayAt(t time.Time) bool {
	if s.Away.Kind == ActionNone {
		return false
	}
	for _, w := range s.Windows {
		if w.Contains(t) {
			return true
		}
	}
	return false
}

// AnswerScope は設定の対象。内線（Extension）か利用者の一括設定（UserID）の一方だけを入れる。
type AnswerScope struct {
	Extension string
	UserID    string
}

// EffectiveAnswerSettings は内線に実際に使う設定を返す。持ち主が一括設定を使っていれば一括設定、
// そうでなければ内線の設定。持ち主のいない内線は設定を持たない。
func EffectiveAnswerSettings(ctx context.Context, st Store, e Extension) (AnswerSettings, error) {
	if e.OwnerUserID == "" {
		return AnswerSettings{}, nil
	}
	owner, err := st.GetUser(ctx, e.OwnerUserID)
	if err != nil {
		return AnswerSettings{}, err
	}
	if owner.AnswerBulk {
		return st.GetAnswerSettings(ctx, AnswerScope{UserID: owner.ID})
	}
	return st.GetAnswerSettings(ctx, AnswerScope{Extension: e.Number})
}
