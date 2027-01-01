package cmd

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/riba2534/feishu-cli/internal/clierr"
)

const (
	conciseTextMsg = `{"message_id":"om_text","msg_type":"text","create_time":"1700000100000","parent_id":"om_root",
		"sender":{"id":"ou_a","sender_type":"user","sender_name":"Alice"},"body":{"content":"{\"text\":\"第一行\\n- 第二行\"}"}}`
	conciseCardMsg = `{"message_id":"om_card","msg_type":"interactive","create_time":"1700000200000",
		"sender":{"id":"cli_b","sender_type":"app"},"body":{"content":"{\"body\":{\"elements\":[{\"tag\":\"markdown\",\"content\":\"CI 全部通过\"}]}}"}}`
	conciseForwardMsg = `{"message_id":"om_fwd","msg_type":"merge_forward","create_time":"1700000300000",
		"sender":{"id":"ou_a","sender_type":"user"},"body":{"content":"Merged and Forwarded Message"}}`
	conciseForwardSub = `{"message_id":"om_sub","upper_message_id":"om_fwd","msg_type":"text","create_time":"1700000000000",
		"sender":{"id":"ou_c","sender_type":"user"},"body":{"content":"{\"text\":\"被转发的话\"}"}}`
)

func stubConciseMessages(t *testing.T) {
	t.Helper()
	isolateMsgTokenTestEnv(t)
	byID := map[string]string{
		"om_text": conciseTextMsg,
		"om_card": conciseCardMsg,
		"om_fwd":  conciseForwardMsg + "," + conciseForwardSub,
	}
	t.Cleanup(stubCmdFeishuServer(t, tenantTokenHandler(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/open-apis/im/v1/messages/mget" {
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"items":[%s,%s]}}`, conciseTextMsg, conciseForwardMsg)
			return
		}
		items, ok := byID[strings.TrimPrefix(r.URL.Path, "/open-apis/im/v1/messages/")]
		if !ok {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"items":[%s]}}`, items)
	})))
}

func newMsgReadTestCmd() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Flags().StringP("output", "o", "", "")
	cmd.Flags().Bool("concise", false, "")
	cmd.Flags().String("message-ids", "", "")
	cmd.Flags().String("user-access-token", "", "")
	addCardContentTypeFlag(cmd)
	return cmd
}

func assertConciseOutput(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(out, s) {
			t.Errorf("输出缺少 %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, `"body"`) || strings.Contains(out, "1700000") {
		t.Errorf("不应出现原始 JSON 或毫秒时间戳:\n%s", out)
	}
}

func TestMsgGetConcise(t *testing.T) {
	stubConciseMessages(t)
	get := func(id string) string {
		cmd := newMsgReadTestCmd()
		mustSetFlag(t, cmd, "concise", "true")
		return captureStdout(t, func() {
			if err := getMessageCmd.RunE(cmd, []string{id}); err != nil {
				t.Fatalf("msg get %s 返回错误: %v", id, err)
			}
		})
	}
	assertConciseOutput(t, get("om_text"), "Alice (ou_a) · om_text · 回复 om_root\n", "  第一行\n", "  \\- 第二行\n")
	assertConciseOutput(t, get("om_card"), "· om_card\n", "[卡片] CI 全部通过\n")
	assertConciseOutput(t, get("om_fwd"), "合并转发内容：1 条\n", "· om_sub\n", "被转发的话\n")
}

func TestMsgGetConciseConflictsWithOutput(t *testing.T) {
	cmd := newMsgReadTestCmd()
	mustSetFlag(t, cmd, "concise", "true")
	mustSetFlag(t, cmd, "output", "json")
	if err := getMessageCmd.RunE(cmd, []string{"om_text"}); err == nil || !clierr.HasKind(err, clierr.KindUsage) {
		t.Fatalf("--concise 与 -o json 应互斥，got %v", err)
	}
}

func TestMsgMgetConcise(t *testing.T) {
	stubConciseMessages(t)
	run := func(concise string) string {
		cmd := newMsgReadTestCmd()
		mustSetFlag(t, cmd, "message-ids", "om_text,om_fwd")
		mustSetFlag(t, cmd, "concise", concise)
		return captureStdout(t, func() {
			if err := msgMgetCmd.RunE(cmd, nil); err != nil {
				t.Fatalf("msg mget 返回错误: %v", err)
			}
		})
	}
	assertConciseOutput(t, run("true"), "（2 条）", "· om_text", "· om_fwd\n", "合并转发内容：1 条\n", "被转发的话\n")
	if out := run("false"); !strings.Contains(out, `"messages"`) || !strings.Contains(out, "1700000100000") {
		t.Errorf("默认输出应仍是 JSON:\n%s", out)
	}
}
