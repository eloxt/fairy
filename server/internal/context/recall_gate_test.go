package context

import (
	"testing"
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
