// HTTP 200 里的业务失败信封。只认「对象 + 数值 code >= 400 + 含 msg」。
// 无 code 的 { msg, data: null }、K8s Status、字符串 code、数组和裸字符串都不是这种失败。

export function envelopeError(body: unknown): { code: number; msg: string } | null {
  if (body === null || typeof body !== 'object' || Array.isArray(body)) return null
  if (!('code' in body) || !('msg' in body)) return null
  const code = (body as { code: unknown }).code
  if (typeof code !== 'number' || !(code >= 400)) return null
  return { code, msg: String((body as { msg: unknown }).msg) }
}
