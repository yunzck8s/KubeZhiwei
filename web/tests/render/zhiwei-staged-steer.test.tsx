import { test, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { cleanupDom, mount } from './harness.tsx'
import { useStagedSteerQueue } from '../../src/features/zhiwei/useStagedSteerQueue.ts'
import { executeSteerMessageAction } from '../../src/features/zhiwei/zhiweiTurnActions.ts'
import { createZhiweiStore, NEW_SESSION_ID } from '../../src/stores/useZhiweiStore.ts'
import type { AiSession } from '../../src/api/ai.ts'

afterEach(cleanupDom)

test('暂存插话只在确认成功后移除，防重复请求、失败可重试，保留同文草稿', async () => {
  const sid = 'stage-test'
  const store = createZhiweiStore('alice', null)
  const session = { id: sid, sdk_session_id: 'pi:stage-test' } as AiSession
  store.getState().openHistoricalSession(session)
  store.getState().updateSessionRuntime(sid, (prev) => ({ ...prev, streaming: true, turnSeq: 1, activeTurnId: 't' }))
  store.getState().setSessionDraftInput(sid, 'A')
  let queue!: ReturnType<typeof useStagedSteerQueue>
  function Probe({ user = 'alice', sessionId = sid, readOnly = false }) {
    queue = useStagedSteerQueue({ userId: user, sessionId, readOnly })
    return null
  }
  const view = await mount(<Probe />)
  await act(async () => { queue.enqueue('A') })
  const id = queue.items[0].id
  let calls = 0
  let finish!: (value: boolean) => void
  const delayed = () => {
    calls++
    return new Promise<boolean>((resolve) => { finish = resolve })
  }
  await act(async () => {
    void queue.promoteToSteer(id, delayed)
    void queue.promoteToSteer(id, delayed)
    queue.remove(id)
  })
  assert.equal(calls, 1)
  assert.equal(queue.items[0].sending, true)
  await act(async () => { finish(false) })
  assert.equal(queue.items[0].text, 'A')
  assert.equal(queue.items[0].sending, false)
  await act(async () => {
    await assert.rejects(queue.promoteToSteer(id, async () => { throw new Error('offline') }), /offline/)
  })
  assert.equal(queue.items[0].sending, false)
  await act(async () => {
    await queue.promoteToSteer(id, (text) => executeSteerMessageAction({
      getState: store.getState,
      newSessionId: NEW_SESSION_ID,
      steerChatFn: async (body) => { assert.equal(body.message, 'A') },
      resolveSessionMeta: () => session,
      isSessionReadonlyLegacy: () => false,
      message: { warning: assert.fail, error: assert.fail },
    }, sid, text, 'steer', 't', 'staged'))
  })
  assert.deepEqual(queue.items, [])
  assert.equal(store.getState().draftsById[sid], 'A')

  await act(async () => { queue.enqueue('private') })
  await act(async () => { view.root.render(<Probe sessionId="other" />) })
  await act(async () => { queue.enqueue('another private message') })
  await act(async () => { view.root.render(<Probe user="bob" readOnly />) })
  await act(async () => { view.root.render(<Probe user="bob" sessionId="other" />) })
  assert.deepEqual(queue.items, [])
})
