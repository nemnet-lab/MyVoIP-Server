package store

import (
	"testing"
	"time"
)

func TestAwayWindows(t *testing.T) {
	at := func(day, clock string) time.Time {
		// 2027-01-03 は日曜
		days := map[string]string{"日": "03", "月": "04", "火": "05", "金": "08", "土": "09"}
		v, err := time.ParseInLocation("2006-01-02 15:04", "2027-01-"+days[day]+" "+clock, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	lunch := AwayWindow{Days: []int{1, 2, 3, 4, 5}, Start: 12 * 60, End: 13 * 60}
	night := AwayWindow{Days: []int{5}, Start: 22 * 60, End: 7 * 60}
	sunday := AwayWindow{Days: []int{0}}
	for _, c := range []struct {
		w          AwayWindow
		day, clock string
		want       bool
	}{
		{lunch, "月", "11:59", false}, {lunch, "月", "12:00", true}, {lunch, "月", "12:59", true}, {lunch, "月", "13:00", false}, {lunch, "日", "12:30", false},
		// 日をまたぐ時間帯は、開始した曜日に属する
		{night, "金", "21:59", false}, {night, "金", "22:00", true}, {night, "土", "06:59", true}, {night, "土", "07:00", false}, {night, "土", "22:30", false}, {night, "金", "06:00", false},
		// 開始と終了が同じなら24時間
		{sunday, "日", "00:00", true}, {sunday, "日", "23:59", true}, {sunday, "月", "00:00", false},
	} {
		s := AnswerSettings{Away: AnswerAction{Kind: ActionAnnounce}, Windows: []AwayWindow{{Days: nil, Start: 0, End: 1}, c.w}}
		if got := s.AwayAt(at(c.day, c.clock)); got != c.want {
			t.Errorf("%+v %s %s = %v", c.w, c.day, c.clock, got)
		}
		s.Away.Kind = ActionNone
		if s.AwayAt(at(c.day, c.clock)) {
			t.Error("away must be off without an action")
		}
	}
}
