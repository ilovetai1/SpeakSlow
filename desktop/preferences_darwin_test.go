package main

import "testing"

func TestDictationPreferences(t *testing.T) {
	db := testStore(t)
	o, err := db.options()
	if err != nil || o.autoFormatLists || o.autoLineBreak {
		t.Fatal("formatting must be opt-in", err)
	}
	for _, key := range []string{"auto_format_lists", "auto_line_break"} {
		if err := db.set(key, true); err != nil {
			t.Fatal(err)
		}
	}
	o, err = db.options()
	if err != nil || !o.autoLineBreak || !o.autoFormatLists {
		t.Fatal(err)
	}
	a := &appleEngine{parts: []passage{{0, 1, "上段"}, {1.2, 2, "文字"}, {3.2, 4, "下一段"}}}
	if a.transcript() != "上段文字下一段" || a.joinPassages(true) != "上段文字\n下一段" {
		t.Fatal("pause or raw transcript changed")
	}
	for input, want := range map[string]string{
		"採購，第一，蘋果，第二，咖啡。": "採購：\n1. 蘋果\n2. 咖啡",
		"第一次和第二次":         "第一次和第二次", "第一版跟第二版": "第一版跟第二版", "第一項工作": "第一項工作",
	} {
		if got := formatSpokenList(input); got != want {
			t.Fatalf("got %q", got)
		}
	}
}
