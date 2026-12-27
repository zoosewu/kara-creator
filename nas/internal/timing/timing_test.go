package timing

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	wp "github.com/zoosewu/kara-creator/nas/internal/workerproto"
)

const now = "2026-10-03T12:00:00+08:00"

func TestShiftSpec(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "spec", "shift_timing.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Lines     []wp.Line
		Line      int
		Delta     float64
		Following bool
		Error     *string
		Pushed    []int
		After     struct {
			Lines       []wp.Line
			Adjustments []Adjustment
		}
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		a := &Alignment{Key: "k", Lines: c.Lines}
		pushed, err := a.Shift(c.Line, c.Delta, c.Following, now)
		if c.Error != nil {
			if err == nil || !errors.Is(err, ErrInvalid) || err.Error() != *c.Error {
				t.Errorf("#%d 錯誤應該是 %q，得到 %v", i, *c.Error, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("#%d 不該出錯：%v", i, err)
			continue
		}
		if !reflect.DeepEqual(pushed, c.Pushed) {
			t.Errorf("#%d pushed = %v，應該 %v", i, pushed, c.Pushed)
		}
		if !reflect.DeepEqual(a.Lines, c.After.Lines) {
			got, _ := json.Marshal(a.Lines)
			want, _ := json.Marshal(c.After.Lines)
			t.Errorf("#%d 移動後\n得到 %s\n應該 %s", i, got, want)
		}
		if !reflect.DeepEqual(a.Adjustments, c.After.Adjustments) {
			t.Errorf("#%d 調整紀錄 %+v，應該 %+v", i, a.Adjustments, c.After.Adjustments)
		}
	}
}

func line(text string, start, end float64, words ...wp.Word) wp.Line {
	return wp.Line{Text: text, Start: start, End: end, Words: words}
}

func TestApplyFrom(t *testing.T) {
	a := &Alignment{Lines: []wp.Line{
		line("一", 1, 3, wp.Word{Text: "一", Start: 1, End: 3}),
		line("二", 4, 5, wp.Word{Text: "二", Start: 4, End: 5}),
		line("三", 6, 7, wp.Word{Text: "三", Start: 6, End: 7}),
	}}
	fresh := []wp.Line{line("二", 2.5, 3.5, wp.Word{Text: "二", Start: 2.5, End: 3.5}), line("三", 4, 5)}
	if err := a.ApplyFrom(1, 2.5, fresh, now); err != nil {
		t.Fatal(err)
	}
	if a.Lines[0].End != 2.5 || a.Lines[0].Words[0].End != 2.5 {
		t.Errorf("上一句的尾音應該截到 anchor：%+v", a.Lines[0])
	}
	if len(a.Lines) != 3 || a.Lines[1].Start != 2.5 || a.Lines[2].Start != 4 {
		t.Errorf("%+v", a.Lines)
	}
	if adj := a.Adjustments[0]; adj.Retime != RetimeFrom || *adj.Anchor != 2.5 || adj.Line != 1 {
		t.Errorf("%+v", adj)
	}
	// 尾音至少留 0.05 秒
	b := &Alignment{Lines: []wp.Line{line("一", 1, 3, wp.Word{Text: "一", Start: 2, End: 3}), line("二", 4, 5)}}
	_ = b.ApplyFrom(1, 1.5, []wp.Line{line("二", 1.5, 2)}, now)
	if b.Lines[0].End != 2.05 {
		t.Errorf("%+v", b.Lines[0])
	}
	if err := b.ApplyFrom(0, 0, nil, now); err == nil {
		t.Error("句數不符應該拒絕")
	}
}

func TestApplyLine(t *testing.T) {
	a := &Alignment{Lines: []wp.Line{line("一", 1, 2), line("二", 3, 4)}}
	if err := a.ApplyLine(1, 3, line("二", 3.2, 3.9), now); err != nil {
		t.Fatal(err)
	}
	if a.Lines[1].Start != 3.2 || a.Adjustments[0].Retime != RetimeLine {
		t.Fatalf("%+v", a)
	}
	if err := a.ApplyLine(5, 0, wp.Line{}, now); err == nil {
		t.Fatal("沒有這一句應該拒絕")
	}
}

func TestClone(t *testing.T) {
	a := &Alignment{Lines: []wp.Line{line("一", 1, 2, wp.Word{Text: "一", Start: 1, End: 2})}}
	c := a.Clone()
	c.Lines[0].Words[0].Start = 9
	if a.Lines[0].Words[0].Start != 1 {
		t.Fatal("修改複本不該影響原本的")
	}
}

func TestSetWords(t *testing.T) {
	line := func(times ...float64) wp.Line {
		ln := wp.Line{}
		for i := 0; i+1 < len(times); i += 2 {
			ln.Words = append(ln.Words, wp.Word{Text: "啦", Start: times[i], End: times[i+1]})
		}
		ln.Start, ln.End = times[0], times[len(times)-1]
		return ln
	}
	a := &Alignment{Lines: []wp.Line{line(1, 2, 2, 3), line(4, 4, 4, 4), line(5, 6, 6, 7)}}
	// 和前後句都重疊：使用者的時間照用，前一句壓縮、後一句從前面壓縮
	pushed, err := a.SetWords(1, []Span{{"啦", "", 2.5, 3.5}, {"啦", "", 3.5, 5.5}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if a.Lines[1].Start != 2.5 || a.Lines[1].End != 5.5 || a.Lines[1].Words[1].Start != 3.5 {
		t.Fatalf("%+v", a.Lines[1])
	}
	if a.Lines[0].End > 2.5 || a.Lines[2].Start != 5.5 || a.Lines[2].End != 7 || a.Lines[2].Words[1].Start != 6.25 {
		t.Fatalf("%+v", a.Lines)
	}
	if len(pushed) != 1 || pushed[0] != 2 || !a.adjusted()[1] || !a.adjusted()[2] {
		t.Fatalf("%v %v", pushed, a.adjusted())
	}
	// 後一句剩下的長度不夠：整句往後推
	if _, err := a.SetWords(1, []Span{{"啦", "", 2.5, 3.5}, {"啦", "", 3.5, 6.9}}, now); err != nil || a.Lines[2].Start != 6.9 || a.Lines[2].End <= 7 {
		t.Fatalf("%v %+v", err, a.Lines[2])
	}
	before := a.Clone()
	for _, bad := range [][]Span{{{"啦", "", 2.5, 3}}, {{"啦", "", 3, 4}, {"啦", "", 3.5, 5}}, {{"啦", "", 3, 3}, {"啦", "", 3, 3.1}}, {{"啦", "", 0, 1}, {"啦", "", 1, 2}},
		{{"啦", "", 3, 4}, {"拉", "", 4, 5}}, {{"啦", "", 3, 4}, {"", "", 4, 4}, {"啦", "", 4, 5}}, {}} {
		if _, err := a.SetWords(1, bad, now); err == nil {
			t.Fatalf("應該拒絕 %v", bad)
		}
	}
	if !reflect.DeepEqual(a, before) {
		t.Fatal("出錯時不能修改")
	}
}

func TestSetWordsSplit(t *testing.T) {
	a := &Alignment{Lines: []wp.Line{{Text: "shiny 運命", Start: 1, End: 3,
		Words: []wp.Word{{Text: "shiny ", Start: 1, End: 2}, {Text: "運命", Start: 2, End: 3}}}}}
	// 詞可以切開，也可以再合回去；整句文字不變
	split := []Span{{"shi", "", 1, 1.5}, {"ny ", "", 1.5, 2}, {"運", "", 2, 2.7}, {"命", "", 2.7, 3}}
	if _, err := a.SetWords(0, split, now); err != nil {
		t.Fatal(err)
	}
	ln := a.Lines[0]
	if len(ln.Words) != 4 || LineText(ln) != "shiny 運命" || ln.Words[3] != (wp.Word{Text: "命", Start: 2.7, End: 3}) {
		t.Fatalf("%+v", ln)
	}
	if _, err := a.SetWords(0, []Span{{"shiny ", "", 1, 2}, {"運命", "", 2, 3}}, now); err != nil || len(a.Lines[0].Words) != 2 {
		t.Fatalf("%v %+v", err, a.Lines[0])
	}
	// 照假名切：後面幾段沒有文字，但要接在同一個詞後面
	if _, err := a.SetWords(0, []Span{{"shiny ", "", 1, 2}, {"運命", "う", 2, 2.2}, {"", "んめい", 2.2, 3}}, now); err != nil || LineText(a.Lines[0]) != "shiny 運命" || a.Lines[0].Words[2].Kana != "んめい" {
		t.Fatalf("%v %+v", err, a.Lines[0])
	}
	if _, err := a.SetWords(0, []Span{{"shiny ", "", 1, 2}, {"", "う", 2, 2.2}, {"運命", "んめい", 2.2, 3}}, now); err == nil {
		t.Fatal("沒有文字的段不能接在別的詞後面")
	}
}
