package pullrequest

import (
	"reflect"
	"testing"
)

func TestClosingIssueNumbers(t *testing.T) {
	cases := []struct {
		text string
		want []int
	}{
		{"Fixes #12 and closes #7", []int{12, 7}},
		{"This resolves #3, fixes #3, CLOSE #9", []int{3, 9}},
		{"No keywords here #5", nil},
		{"fixes #0 invalid", nil},
	}
	for _, tc := range cases {
		got := closingIssueNumbers(tc.text)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("closingIssueNumbers(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}
