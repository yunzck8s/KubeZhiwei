import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { clusterSubtitle } from '../src/lib/clusterLabel.ts'

describe('clusterSubtitle', () => {
  it('prefixes a named cluster and joins the remaining part', () => {
    assert.equal(clusterSubtitle('prod', '命名空间 全部'), '集群 prod · 命名空间 全部')
  })

  it('skips the cluster segment when the label is empty', () => {
    assert.equal(clusterSubtitle('', '命名空间 全部'), '命名空间 全部')
    assert.equal(clusterSubtitle(''), '')
  })

  it('joins several parts after the cluster name', () => {
    assert.equal(
      clusterSubtitle('prod', '命名空间 default', '持久卷、声明与存储类'),
      '集群 prod · 命名空间 default · 持久卷、声明与存储类',
    )
  })
})
