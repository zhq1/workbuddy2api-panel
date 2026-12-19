package panel

import (
	"os"
	"strings"
	"testing"
)

// RV-13：revoke 状态必须逐项出现在筛选、徽标、按钮与请求参数中。
func TestAppJSRevokeReattachUI(t *testing.T) {
	raw, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, want := range []string{
		`['revoke_blocked', 'revoke 待接回']`,
		`if (s.revoke_blocked) return 'revoke_blocked';`,
		`revoke · 需重登接回`,
		`data-a="reattach"`,
		`'/revoke_reattach'`,
		`confirm: true, owner: reattachOwner`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}
