package context

import (
	"testing"

	"github.com/eloxt/fairy/server/internal/memory"
)

func TestV214_EvaluateAutoRecallGate_TableDriven(t *testing.T) {
	tests := []struct {
		name       string
		in         RecallGateInput
		wantSkip   bool
		wantReason RecallGateReason
	}{
		// --- Class A: Short Acks & Confirmations (CN & EN) ---
		{name: "cn_ack_hao", in: RecallGateInput{PureUserText: "好"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "cn_ack_haode", in: RecallGateInput{PureUserText: "好的！"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "cn_ack_mingbai", in: RecallGateInput{PureUserText: "明白"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "cn_ack_shoudao", in: RecallGateInput{PureUserText: "收到"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "cn_ack_xiexie", in: RecallGateInput{PureUserText: "谢谢"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "cn_ack_jixu", in: RecallGateInput{PureUserText: "继续"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "cn_ack_kaishiba", in: RecallGateInput{PureUserText: "开始吧"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "cn_ack_combo", in: RecallGateInput{PureUserText: "好的，继续"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "cn_ack_combo_thanks", in: RecallGateInput{PureUserText: "收到，谢谢！"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "en_ack_ok", in: RecallGateInput{PureUserText: "ok"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "en_ack_got_it", in: RecallGateInput{PureUserText: "Got it!"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "en_ack_thanks", in: RecallGateInput{PureUserText: "thanks"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "en_ack_continue", in: RecallGateInput{PureUserText: "continue"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "en_ack_sounds_good", in: RecallGateInput{PureUserText: "sounds good"}, wantSkip: true, wantReason: RecallGateReasonShortAck},
		{name: "en_ack_combo", in: RecallGateInput{PureUserText: "ok, thanks!"}, wantSkip: true, wantReason: RecallGateReasonShortAck},

		// --- Class B: Pure Self-Contained Local Text Transformations (>= 20 runes payload, no cross-turn ref) ---
		{
			name:       "cn_transform_translate_self_contained",
			in:         RecallGateInput{PureUserText: "把下面这段翻译成英文：我们本周完成了单活时间线无感预压缩架构的全面压测与验收。"},
			wantSkip:   true,
			wantReason: RecallGateReasonSelfContainedTransform,
		},
		{
			name:       "cn_transform_polish_self_contained",
			in:         RecallGateInput{PureUserText: "帮我润色以下这段公告：\n系统将于今晚十点进行短暂维护，期间所有后台异步任务会自动平滑重试。"},
			wantSkip:   true,
			wantReason: RecallGateReasonSelfContainedTransform,
		},
		{
			name:       "cn_transform_summarize_self_contained",
			in:         RecallGateInput{PureUserText: "总结以下内容：本次发布移除了冗余日志，将上下文压缩延迟降至零毫秒并补齐了指针防幻觉校验。"},
			wantSkip:   true,
			wantReason: RecallGateReasonSelfContainedTransform,
		},
		{
			name:       "en_transform_translate_self_contained",
			in:         RecallGateInput{PureUserText: "Translate the following into Japanese: Please review the quarterly architecture document before Friday afternoon."},
			wantSkip:   true,
			wantReason: RecallGateReasonSelfContainedTransform,
		},
		{
			name:       "en_transform_proofread_self_contained",
			in:         RecallGateInput{PureUserText: "Please proofread this paragraph:\nThe deployment pipeline automatically validates database migrations before applying changes."},
			wantSkip:   true,
			wantReason: RecallGateReasonSelfContainedTransform,
		},

		// Class B negative exclusions (cross-turn / history / personal style cues -> MUST NOT skip)
		{name: "cn_transform_cross_turn_last_time", in: RecallGateInput{PureUserText: "像上次那样帮我总结下面这段：系统维护完成后将恢复所有定时任务调度。"}, wantSkip: false},
		{name: "cn_transform_personal_style", in: RecallGateInput{PureUserText: "按我平时风格润色下面这段：系统维护完成后将恢复所有定时任务调度。"}, wantSkip: false},
		{name: "cn_transform_compare_previous", in: RecallGateInput{PureUserText: "结合之前那份文档总结下面这段：系统维护完成后将恢复所有定时任务调度。"}, wantSkip: false},
		{name: "cn_transform_too_short_no_payload", in: RecallGateInput{PureUserText: "帮我翻译一下"}, wantSkip: false},

		// R1 P1-2: Multi-line header, post-colon, and trailing payload cross-turn cues MUST NOT false-skip!
		{
			name:     "p1_2_multiline_header_cross_turn_gangcai",
			in:       RecallGateInput{PureUserText: "把下面这段翻译成英文\n要求结合刚才讨论的背景：\nThis is a sufficiently long English or Chinese text payload to exceed twenty runes."},
			wantSkip: false,
		},
		{
			name:     "p1_2_post_colon_cross_turn_zhiqian",
			in:       RecallGateInput{PureUserText: "润色：按我之前发过的风格改写下面这段很长的产品介绍文字，确保自然流畅。"},
			wantSkip: false,
		},
		{
			name:     "p1_2_trailing_payload_cross_turn_shangci",
			in:       RecallGateInput{PureUserText: "翻译成英文：\n这段很长的待翻译文字内容超过二十个字符用于验证尾部指代词。\n注意和上次的术语保持一致"},
			wantSkip: false,
		},
		{
			name:     "p1_2_en_trailing_payload_cross_turn_earlier",
			in:       RecallGateInput{PureUserText: "Translate the following:\nThis is a sufficiently long paragraph to exceed twenty runes.\nKeep it consistent with what we talked about earlier."},
			wantSkip: false,
		},

		// R1 P2-8: CN polite prefixes on Class B headers ("帮我把下面...", "请帮我把以下...") match Class B,
		// while cross-turn cues still force Skip: false.
		{
			name:       "p2_8_cn_polite_prefix_bangwo_ba_xiamian",
			in:         RecallGateInput{PureUserText: "帮我把下面这段翻译成英文：\n我们本周完成了单活时间线无感预压缩架构的全面压测与验收。"},
			wantSkip:   true,
			wantReason: RecallGateReasonSelfContainedTransform,
		},
		{
			name:       "p2_8_cn_polite_prefix_qingbangwo_ba_yixia",
			in:         RecallGateInput{PureUserText: "请帮我把以下内容整理成表格：\n项目A进度百分之九十负责人张三，项目B进度百分之八十负责人李四。"},
			wantSkip:   true,
			wantReason: RecallGateReasonSelfContainedTransform,
		},
		{
			name:     "p2_8_cn_polite_prefix_with_cross_turn_still_passes",
			in:       RecallGateInput{PureUserText: "麻烦帮我把下面这段润色一下，注意和上次的风格保持一致：\n系统将于今晚十点进行短暂维护，期间所有后台异步任务会自动平滑重试。"},
			wantSkip: false,
		},

		// R1 P2-9: Fenced code block Class B transforms via RawUserText (ExtractPureUserTextKeepCodeBlocks).
		{
			name: "p2_9_fenced_code_block_class_b_skip",
			in: RecallGateInput{
				PureUserText: memory.ExtractPureUserText("格式化下面的 JSON：\n```json\n{\"service\":\"fairy\",\"feature\":\"v214_context_polishing\",\"enabled\":true}\n```"),
				RawUserText:  memory.ExtractPureUserTextKeepCodeBlocks("格式化下面的 JSON：\n```json\n{\"service\":\"fairy\",\"feature\":\"v214_context_polishing\",\"enabled\":true}\n```"),
			},
			wantSkip:   true,
			wantReason: RecallGateReasonSelfContainedTransform,
		},
		{
			name: "p2_9_fenced_code_block_with_cross_turn_passes",
			in: RecallGateInput{
				PureUserText: memory.ExtractPureUserText("格式化下面的 JSON，顺便参考我们刚才讨论的字段：\n```json\n{\"service\":\"fairy\",\"feature\":\"v214_context_polishing\",\"enabled\":true}\n```"),
				RawUserText:  memory.ExtractPureUserTextKeepCodeBlocks("格式化下面的 JSON，顺便参考我们刚才讨论的字段：\n```json\n{\"service\":\"fairy\",\"feature\":\"v214_context_polishing\",\"enabled\":true}\n```"),
			},
			wantSkip: false,
		},
		{
			name: "p2_9_ack_plus_code_fence_must_not_skip_as_short_ack",
			in: RecallGateInput{
				PureUserText: memory.ExtractPureUserText("好的\n```go\nfunc main() { println(\"hello world from code fence\") }\n```"),
				RawUserText:  memory.ExtractPureUserTextKeepCodeBlocks("好的\n```go\nfunc main() { println(\"hello world from code fence\") }\n```"),
			},
			wantSkip: false,
		},

		// --- Class C: Empty & Pending Approval/Question Receipts ---
		{name: "empty_text", in: RecallGateInput{PureUserText: "   \n\t  "}, wantSkip: true, wantReason: RecallGateReasonEmpty},
		{name: "pending_approval_receipt", in: RecallGateInput{PureUserText: "确认执行", HasPendingApprovals: true}, wantSkip: true, wantReason: RecallGateReasonEmpty},
		{name: "pending_question_receipt", in: RecallGateInput{PureUserText: "approve", HasConvergedQs: true}, wantSkip: true, wantReason: RecallGateReasonEmpty},

		// --- Hard-Pass Whitelist (MUST NEVER SKIP) ---
		{name: "whitelist_reply_to_overrides_ack", in: RecallGateInput{PureUserText: "好的", HasReplyTo: true}, wantSkip: false},
		{name: "whitelist_reply_to_overrides_continue", in: RecallGateInput{PureUserText: "继续", HasReplyTo: true}, wantSkip: false},
		{name: "whitelist_history_intent_cn_last_time", in: RecallGateInput{PureUserText: "上次那个呢"}, wantSkip: false},
		{name: "whitelist_history_intent_cn_remember", in: RecallGateInput{PureUserText: "还记得吗"}, wantSkip: false},
		{name: "whitelist_history_intent_en", in: RecallGateInput{PureUserText: "do you remember?"}, wantSkip: false},
		{name: "whitelist_personal_memory_cn", in: RecallGateInput{PureUserText: "按我习惯来"}, wantSkip: false},
		{name: "whitelist_personal_memory_allergy", in: RecallGateInput{PureUserText: "我的过敏"}, wantSkip: false},
		{name: "whitelist_personal_memory_en", in: RecallGateInput{PureUserText: "as usual"}, wantSkip: false},
		{name: "whitelist_short_fact_kyoto_hotel", in: RecallGateInput{PureUserText: "京都酒店呢？"}, wantSkip: false},
		{name: "whitelist_short_fact_flight", in: RecallGateInput{PureUserText: "航班号呢？"}, wantSkip: false},
		{name: "whitelist_short_fact_redis_port", in: RecallGateInput{PureUserText: "Redis 端口？"}, wantSkip: false},
		{name: "whitelist_short_fact_en", in: RecallGateInput{PureUserText: "what's the port?"}, wantSkip: false},

		// --- Normal substantive queries (MUST PASS) ---
		{name: "normal_query_cn", in: RecallGateInput{PureUserText: "帮我查一下下周去大阪的机票价格和酒店推荐"}, wantSkip: false},
		{name: "normal_query_en", in: RecallGateInput{PureUserText: "How should we design the PostgreSQL partition key for events?"}, wantSkip: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dec := EvaluateAutoRecallGate(tc.in)
			if dec.Skip != tc.wantSkip {
				t.Fatalf("EvaluateAutoRecallGate(%+v) = %+v, want Skip=%v (reason=%q)", tc.in, dec, tc.wantSkip, tc.wantReason)
			}
			if tc.wantSkip && tc.wantReason != "" && dec.Reason != tc.wantReason {
				t.Fatalf("EvaluateAutoRecallGate(%+v) reason = %q, want %q", tc.in, dec.Reason, tc.wantReason)
			}
		})
	}
}

func BenchmarkEvaluateAutoRecallGate(b *testing.B) {
	samples := []RecallGateInput{
		{PureUserText: "好的，继续"},
		{PureUserText: "把下面这段翻译成英文：我们本周完成了单活时间线无感预压缩架构的全面压测与验收。"},
		{PureUserText: "京都酒店呢？"},
		{PureUserText: "上次你提到的 Redis 配置方案还记得吗"},
		{PureUserText: "帮我写一份下周 Q3 架构评审的议程和风险清单，重点覆盖多租户隔离与灰度回滚策略"},
		{PureUserText: "ok, thanks!"},
		{PureUserText: "好的", HasReplyTo: true},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = EvaluateAutoRecallGate(samples[i%len(samples)])
	}
}
