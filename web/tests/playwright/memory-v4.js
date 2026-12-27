// 从仓库根目录启动 npm --prefix web run dev -- --host 127.0.0.1 --port 5288 --strictPort
// 使用 Playwright MCP browser_run_code_unsafe，filename 传 web/tests/playwright/memory-v4.js。
// 每个尺寸创建独立浏览器上下文，拦截所有 API，完成后清理上下文。
async (page) => {
  const results = []
  for (const [width, height] of [[1366, 880], [390, 844]]) {
    const browser = page.context().browser()
    const ctx = await browser.newContext({ viewport: { width, height }, serviceWorkers: 'block' })
    try {
      const test = await ctx.newPage()
      const errors = []
      const writes = []
      test.on('pageerror', (err) => errors.push(err.message))
      const check = (ok, message) => { if (!ok) throw Error(message) }
      let user = 'alice'
      let fail = false
      let prefs = { auto_memory_enabled: false, hygiene_enabled: false, revision: 1 }
      let policy = { claude_md: '优先核查实际运行状态。', revision: 7, previous_revision: 6, previous_claude_md: '核查运行状态。' }
      const base = {
        revision: 2, status: 'active', tags: ['网关'], kind: 'note', source_kind: 'manual',
        user_edited: true, cluster_scope: 'dev', namespace_scope: 'ops', last_verified_at: '2026-12-24T19:20:30Z',
        content: '排查超时先核对连接池。', id: 'm', title: '网关超时排查',
      }
      let items = [
        base,
        { ...base, id: 'c', title: '首选日志入口', conflict_note: {
          proposed_action: 'correct', proposed_content: '使用内部日志中心', evidence_summary: '会话中明确补充',
        } },
        { ...base, id: 'a', status: 'archived', title: '限流核查' },
      ]
      const exp = {
        id: 'e', status: 'published', revision: 2, title: '回源连接失效', symptoms: '502 响应',
        root_cause: '旧连接超时', resolution: '更新连接池', verification_steps: '检查响应',
        applicability: '回源排障', cluster_scope: 'dev', hit_count: 1, irrelevant_count: 1, tags: [],
        verified_at: '2026-12-23T12:30:00Z', expires_at: '2099-12-25T12:30:00Z',
      }
      await test.addInitScript(() => {
        window.memoryTest = true
        localStorage.setItem('kubea-token', 'memory-fixture')
      })
      await test.route('http://127.0.0.1:5288/api/**', async (route) => {
        const req = route.request()
        const path = req.url().split('/api/').at(-1).split('?')[0]
        const method = req.method()
        const body = req.postDataJSON()
        const ok = (data) => route.fulfill({ json: { data } })
        if (method !== 'GET') writes.push({ path, method, body })
        if (path === 'auth/me') return ok({
          user: { id: user }, roles: [], platform_permissions: ['agent.chat', 'agent.settings.manage', 'agent.skill.manage'],
          cluster_grants: { dev: { namespace_permissions: { ops: ['agent.chat'] } } },
        })
        if (path.endsWith('/personal')) {
          if (fail) {
            fail = false
            return route.fulfill({ status: 503, json: { msg: '暂时无法加载' } })
          }
          return ok(user === 'alice' ? items : [{ ...base, id: 'b', title: '另一位同事', content: '仅本人可见' }])
        }
        if (path.endsWith('/preference')) {
          if (body) prefs = { ...prefs, ...body, revision: prefs.revision + 1 }
          return ok(prefs)
        }
        if (path.endsWith('/runs') || path.endsWith('/run')) {
          const run = { run_id: 'history', status: 'succeeded', scanned_memories: 8, archived_count: 2, started_at: '2026-12-26T10:10:00Z' }
          return ok(path.endsWith('/run') ? run : [run])
        }
        if (path.endsWith('/revisions')) {
          const old = { ...base, revision: 1, content: '检查网关。' }
          return ok([
            { op: 'correct', revision: 2, before: old, after: base, evidence_summary: '已复核运行状态' },
            { op: 'create', revision: 1, after: old },
          ])
        }
        if (path.endsWith('/rollback')) {
          items[0] = { ...base, revision: 3, content: '检查网关。' }
          return ok(items[0])
        }
        if (path.endsWith('/restore')) {
          const item = items.find((i) => i.id === 'a')
          item.status = 'active'
          item.revision++
          return ok(item)
        }
        if (path.endsWith('/resolve-conflict')) {
          const item = items.find((i) => i.id === 'c')
          item.content = item.conflict_note.proposed_content
          delete item.conflict_note
          item.revision++
          return ok(item)
        }
        if (path.endsWith('/experiences')) return ok([exp, { ...exp, id: 'old', expires_at: '2020-01-01', title: '旧版经验' }])
        if (path.endsWith('/reference')) { exp.hit_count++; return ok({ recorded: true, renewed: true }) }
        if (path.endsWith('/publish')) return ok(exp)
        if (path.endsWith('/memory')) return ok(policy)
        if (path.endsWith('/claude-md')) {
          policy = {
            ...policy, revision: policy.revision + 1, claude_md: body.restore_previous ? policy.previous_claude_md : body.content,
            previous_claude_md: policy.claude_md, previous_revision: policy.revision,
          }
          return ok(policy)
        }
        if (method === 'DELETE' && req.url().includes('expected_revision=3')) {
          items = items.filter((i) => !path.endsWith('/' + i.id))
          return ok(null)
        }
        if (path.endsWith('/undo')) return ok({ undone: true })
        errors.push(path)
        return route.abort()
      })
      const click = (text) => test.getByText(text, { exact: true }).first().click({ timeout: 5000 })
      const show = (text) => test.getByText(text).first().waitFor({ timeout: 5000 })
      const fit = async () => check(await test.evaluate(() => document.documentElement.scrollWidth <= innerWidth), '横向溢出')
      await test.goto('http://127.0.0.1:5288/tests/playwright/memory-v4.html')
      await test.getByText('网关超时排查').waitFor({ timeout: 15000 })
      for (const name of ['自动记忆', '定期整理']) {
        await test.getByRole('switch', { name }).click()
        await test.getByRole('switch', { name, checked: true }).waitFor()
      }
      await click('立即整理')
      await click('整理历史 · 最近 10 次')
      await show('检查 8 条记忆')
      await fit()
      await click('修订历史')
      await show('已复核运行状态')
      await click('恢复到此版本')
      await click('确认回滚')
      await show('v3')
      await click('待核对 1')
      await show('会话中明确补充')
      await click('采用新内容')
      await show('待核对 0')
      await click('失效或归档 1')
      await click('恢复')
      await click('确认恢复')
      await show('失效或归档 0')
      await click('活跃 3')
      await show('使用内部日志中心')
      fail = true
      await click('刷新')
      await show('暂时无法加载')
      await show('首选日志入口')
      await click('立即重试')
      await test.getByText('暂时无法加载').waitFor({ state: 'hidden' })
      for (const name of ['选择「首选日志入口」', '选择「限流核查」']) await test.getByLabel(name).click()
      await click('删除选中项（2）')
      await show('永久删除 2 条个人记忆')
      await click('永久删除')
      await show('已删除 2 条')
      await show('活跃 1')
      await click('团队经验')
      await show('复核并发布')
      await fit()
      await click('标记引用')
      await show('命中 2 次')
      await click('复核并发布')
      await click('平台规范')
      await show('生效版本 v7')
      await fit()
      const edit = test.getByLabel('平台运维规范（CLAUDE.md）')
      await edit.fill('核对集群和命名空间')
      await click('保存规范')
      await show('生效版本 v8')
      await click('预览上一版 v7')
      await click('恢复上一版')
      await click('确认恢复')
      await show('生效版本 v9')
      await edit.fill('')
      await click('保存规范')
      await click('确认清空')
      await show('生效版本 v10')
      await fit()
      await click('个人记忆')
      await show('网关超时排查')
      await test.evaluate(() => window.testMemorySignal())
      await click('本轮召回 1 条记忆')
      await click('有帮助')
      await test.keyboard.press('Escape')
      await click('撤销')
      await test.getByText('撤销', { exact: true }).waitFor({ state: 'hidden' })
      user = 'bob'
      await test.evaluate(() => window.refreshMemoryUser())
      await show('另一位同事')
      const body = await test.locator('body').innerText()
      for (const text of ['网关超时排查', '收件箱', '本轮召回', '待确认建议', '已自动纠正']) check(!body.includes(text), text)
      check(writes.filter((r) => r.path.endsWith('/preference')).map((r) => r.body.expected_revision).join(',') === '1,2', '偏好版本')
      check(writes.find((r) => r.body?.confirm_clear)?.body.expected_revision === 9, '平台版本')
      check(writes.find((r) => r.body?.event_type === 'adopt')?.body.expected_revision === 2, '反馈版本')
      check(writes.find((r) => r.path.endsWith('/undo'))?.body.expected_revision === 3, '撤销版本')
      check(errors.length === 0, errors.join(', '))
      results.push({ width, height, writes: writes.length })
    } finally {
      await ctx.close()
    }
  }
  return results
}
