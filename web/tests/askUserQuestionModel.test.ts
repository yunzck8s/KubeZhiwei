import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  buildAskUserAnswers,
  createInitialQuestionDrafts,
  extractExitPlanMarkdown,
  formatAnsweredSummary,
  getPendingConfirmStatusCopy,
  isAskUserSubmittable,
  parseAskUserQuestions,
  resolveExitPlanMarkdown,
  resolveQuestionReceipt,
  toggleCustomSelection,
  toggleOptionSelection,
} from '../src/lib/askUserQuestionModel.ts'
import { describeTool, toolFamilyLabel } from '../src/lib/toolLabel.ts'

describe('askUserQuestionModel', () => {
  it('parses single-select and multi-select questions while normalizing options and previews', () => {
    const parsed = parseAskUserQuestions({
      questions: [
        {
          question: '要排查哪个命名空间？',
          header: '命名空间',
          multiSelect: false,
          options: [
            { label: 'prod-api', description: '核心业务生产空间', preview: 'ns: prod-api' },
            { label: 'kube-system', description: '集群基础设施组件' },
          ],
        },
        {
          question: '需要收集哪些诊断信息？',
          header: '诊断项',
          multiSelect: true,
          options: ['容器日志', { label: 'K8s 事件', description: '近 30 分钟 Warning 事件' }],
        },
        { question: '   ' },
      ],
    })

    assert.equal(parsed.length, 2)
    assert.deepEqual(parsed[0], {
      question: '要排查哪个命名空间？',
      header: '命名空间',
      multiSelect: false,
      options: [
        { label: 'prod-api', description: '核心业务生产空间', preview: 'ns: prod-api' },
        { label: 'kube-system', description: '集群基础设施组件' },
      ],
    })
    assert.deepEqual(parsed[1], {
      question: '需要收集哪些诊断信息？',
      header: '诊断项',
      multiSelect: true,
      options: [
        { label: '容器日志', description: '' },
        { label: 'K8s 事件', description: '近 30 分钟 Warning 事件' },
      ],
    })
    assert.deepEqual(parseAskUserQuestions(null), [])
    assert.deepEqual(parseAskUserQuestions([]), [])
  })

  it('handles single-select, multi-select (", " join), custom input toggling, and submittability', () => {
    const questions = parseAskUserQuestions({
      questions: [
        {
          question: '选择目标集群？',
          header: '集群',
          multiSelect: false,
          options: [
            { label: 'TST-1', description: '测试环境' },
            { label: 'PROD-1', description: '生产环境' },
          ],
        },
        {
          question: '选择排查范围？',
          header: '范围',
          multiSelect: true,
          options: [
            { label: 'Pod 日志', description: '标准输出' },
            { label: 'JVM 线程栈', description: 'jstack' },
          ],
        },
      ],
    })

    const drafts = createInitialQuestionDrafts(questions)
    assert.equal(isAskUserSubmittable(questions, drafts), false)

    // 单选：先选自定义，再点预设项应自动关闭自定义
    drafts[0] = toggleCustomSelection(drafts[0], false)
    assert.equal(drafts[0].useCustom, true)
    assert.deepEqual(drafts[0].selectedLabels, [])
    drafts[0] = toggleOptionSelection(drafts[0], 'TST-1', false)
    assert.equal(drafts[0].useCustom, false)
    assert.deepEqual(drafts[0].selectedLabels, ['TST-1'])

    // 第 2 题尚未作答时仍不可提交
    assert.equal(isAskUserSubmittable(questions, drafts), false)

    // 多选：勾选预设项 + 自定义文本，按 ", " 拼接（对齐 SDK 契约）
    drafts[1] = toggleOptionSelection(drafts[1], 'Pod 日志', true)
    drafts[1] = toggleOptionSelection(drafts[1], 'JVM 线程栈', true)
    drafts[1] = toggleOptionSelection(drafts[1], 'Pod 日志', true)
    drafts[1] = toggleCustomSelection(drafts[1], true)
    drafts[1] = { ...drafts[1], customText: '  网络抓包  ' }

    assert.equal(isAskUserSubmittable(questions, drafts), true)
    assert.deepEqual(buildAskUserAnswers(questions, drafts), {
      '选择目标集群？': 'TST-1',
      '选择排查范围？': 'JVM 线程栈, 网络抓包',
    })
  })

  it('extracts ExitPlanMode markdown, answered summaries, and Chinese tool labels', () => {
    assert.equal(extractExitPlanMarkdown({ plan: '## 方案\n1. 先观察' }), '## 方案\n1. 先观察')
    assert.equal(extractExitPlanMarkdown({ plan: '   ' }), '')
    assert.equal(extractExitPlanMarkdown(null), '')

    assert.equal(
      formatAnsweredSummary({
        answers: { '要排查哪个命名空间？': 'prod-api', '动作？': '收集日志, 导出线程栈' },
      }),
      '已选择：prod-api · 收集日志, 导出线程栈',
    )
    assert.equal(formatAnsweredSummary({ answers: {} }), '')

    assert.deepEqual(
      describeTool('AskUserQuestion', {
        questions: [
          { header: '命名空间', question: '要排查哪个命名空间？' },
          { header: '范围', question: '范围？' },
        ],
      }),
      { text: '提问确认 · 命名空间（共 2 题）', known: true },
    )
    assert.deepEqual(describeTool('EnterPlanMode', {}), { text: '进入规划模式', known: true })
    assert.equal(toolFamilyLabel('AskUserQuestion'), '向用户提问')
    assert.equal(toolFamilyLabel('EnterPlanMode'), '进入规划模式')
    assert.equal(toolFamilyLabel('ListMcpResourcesTool'), '列出 MCP 资源')
  })

  it('preserves leading/trailing whitespace on question keys and option labels, resolves transcript receipts, and maps shared status copy', () => {
    const rawQ = ' 选择环境？ '
    const rawOpt = ' prod-api '
    const parsed = parseAskUserQuestions({
      questions: [
        {
          question: rawQ,
          header: '环境',
          multiSelect: false,
          options: [{ label: rawOpt, description: '生产环境' }],
        },
      ],
    })
    assert.equal(parsed[0]?.question, rawQ)
    assert.equal(parsed[0]?.options[0]?.label, rawOpt)

    const drafts = [toggleOptionSelection(createInitialQuestionDrafts(parsed)[0], rawOpt, false)]
    assert.deepEqual(buildAskUserAnswers(parsed, drafts), { [rawQ]: rawOpt })

    assert.equal(
      resolveQuestionReceipt({ answers: { [rawQ]: rawOpt } }),
      '已选择：prod-api',
    )
    assert.equal(resolveQuestionReceipt({ answers: {} }), '已跳过提问')
    assert.equal(
      resolveQuestionReceipt(
        {},
        'Your questions have been answered: "选择环境？"="prod-api", "范围？"="容器日志, 事件". You can now continue with these answers in mind.',
      ),
      '已选择：prod-api · 容器日志, 事件',
    )
    assert.equal(resolveQuestionReceipt({}, 'The user did not answer the questions.'), '已跳过提问')
    assert.equal(resolveQuestionReceipt({}, 'The user responded: 请先只读排查'), '已回复：请先只读排查')

    assert.equal(
      resolveExitPlanMarkdown({}, 'User has approved your plan.\n\n## Approved Plan:\n### 1. 先检查事件'),
      '### 1. 先检查事件',
    )
    assert.equal(
      resolveExitPlanMarkdown({ plan: '## 直接方案' }, '## Approved Plan:\n## 旧文本'),
      '## 直接方案',
    )

    assert.deepEqual(getPendingConfirmStatusCopy('AskUserQuestion'), {
      timelinePrefix: '等待回答问题',
      streamingLabel: '等待补充信息与选择…',
    })
    assert.deepEqual(getPendingConfirmStatusCopy('ExitPlanMode'), {
      timelinePrefix: '等待方案确认',
      streamingLabel: '等待确认执行方案…',
    })
    assert.deepEqual(getPendingConfirmStatusCopy('Bash'), {
      timelinePrefix: '等待授权确认',
      streamingLabel: '等待操作授权确认…',
    })
  })
})
