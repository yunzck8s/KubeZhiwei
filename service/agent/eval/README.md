# Agent 诊断 eval 回归集

每次修改 prompt / 工具 / 模型配置后，用历史真实故障 case 回归，防止诊断质量回退。

## case 格式（cases/*.json）

```json
{
  "name": "case 标识",
  "question": "发给 agent 的问题（模拟用户输入，含告警上下文）",
  "context": { "cluster": "TST-1", "namespace": "xxx" },
  "expect_keywords": ["根因", "关键词1", "关键词2"],
  "note": "人工结论（当时真实根因），用于人工复核"
}
```

## 运行

前置：kubea 与 sidecar 已启动、provider 已配置（能用真实集群数据回答）。

```bash
./run.sh http://127.0.0.1:19090
```

逐 case 调 `/api/agent/chat`，聚合 message_delta 为最终回答，命中全部 expect_keywords 记为 PASS。
结果写 `results/<case>.txt`（完整回答）+ stdout 汇总。

P1 验收门槛：10 个真实 case 根因命中 ≥7。
