import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

// R3.5 页面与样式契约：这些行为靠浏览器预览逐项看过（见交接），这里把「写法」钉住，防止后续改回去。
// R4-P0b（审查 M-3）：每条断言绑定到具体的函数体 / JSX 元素，不再用整文件级正则。
const root = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const read = (p: string) => readFileSync(`${root}/${p}`, 'utf8')

const deployment = read('src/views/CreateDeployment.tsx')
const service = read('src/views/CreateService.tsx')
const css = read('src/styles/links.css')
const certs = read('src/views/nginx-gateway/CertificatesTab.tsx')

/** 取函数体：从「函数头」起，按花括号配平到函数结束。 */
function bodyOf(src: string, head: string): string {
  const start = src.indexOf(head)
  assert.ok(start >= 0, `${head} not found`)
  let depth = 0
  for (let i = src.indexOf('{', start); i < src.length; i++) {
    if (src[i] === '{') depth++
    else if (src[i] === '}' && --depth === 0) return src.slice(start, i + 1)
  }
  assert.fail(`${head}: unbalanced braces`)
}

/** 取包含 needle 的那一个 JSX 元素：从它前面最近的 `<Tag` 起，到花括号配平后的第一个 `/>`。 */
function elementAround(src: string, needle: string, tag: string): string {
  const at = src.indexOf(needle)
  assert.ok(at >= 0, `${needle} not found`)
  const start = src.lastIndexOf(`<${tag}`, at)
  assert.ok(start >= 0, `<${tag} before ${needle} not found`)
  let depth = 0
  for (let i = start; i < src.length - 1; i++) {
    if (src[i] === '{') depth++
    else if (src[i] === '}') depth--
    else if (depth === 0 && src[i] === '/' && src[i + 1] === '>') return src.slice(start, i + 2)
  }
  assert.fail(`<${tag}> around ${needle} is not self-closing`)
}

/** 取包含 needle 的那个元素的开标签：从最近的 `<Tag` 起，到花括号配平后的第一个 `>`（含 props 里的 footer 等大块表达式）。 */
function openingTagAround(src: string, needle: string, tag: string): string {
  const at = src.indexOf(needle)
  assert.ok(at >= 0, `${needle} not found`)
  const start = src.lastIndexOf(`<${tag}`, at)
  assert.ok(start >= 0, `<${tag} before ${needle} not found`)
  let depth = 0
  for (let i = start; i < src.length; i++) {
    if (src[i] === '{') depth++
    else if (src[i] === '}') depth--
    else if (depth === 0 && src[i] === '>' && src[i - 1] !== '=') return src.slice(start, i + 1)
  }
  assert.fail(`<${tag}> around ${needle} has no closing '>'`)
}

test('R-2: CreateDeployment validates on submit only (离开字段不报错)', () => {
  assert.match(deployment, /useZodForm\(createDeploymentSchema, \{[^}]*?mode: 'onSubmit'/s)
})

test('R-6: .cds-link is unlayered, has :hover and :focus-visible; both pages use it and no inline color override remains', () => {
  assert.doesNotMatch(css, /@layer/, 'links.css must stay unlayered or the rule loses to Tailwind utilities again')
  for (const sel of ['.cds-link {', '.cds-link:hover {', '.cds-link:focus-visible {']) assert.ok(css.includes(sel), `${sel} missing`)
  assert.match(read('src/main.tsx'), /import '\.\/styles\/links\.css'/, 'links.css is imported by main.tsx')
  assert.match(deployment, /<Link to="\/workloads\/deployments" className="cds-link">/)
  assert.doesNotMatch(deployment, /color: 'inherit'/)
  assert.match(service, /<Link to="\/services\/services" className="cds-link /)
})

test('R-7: validation errors stay in the fields (no toast) and the first invalid control is focused, on both pages', () => {
  for (const [name, src] of [['CreateService', service], ['CreateDeployment', deployment]] as const) {
    assert.match(src, /shouldFocusError: false/, `${name}: focus is done by the effect`)
    assert.match(src, /\[aria-invalid="true"\]'\)\?\.focus\(\)/, `${name}: focuses the first aria-invalid control`)
  }
  assert.doesNotMatch(service, /firstCreateServiceError/)
  assert.doesNotMatch(service, /message\.error\(first/)
  // toast 只留给接口失败：message.error 只能出现在 onSubmit 的 catch 里。
  // 以后在别处合理新增一条接口失败提示不会让它变红的写法是「放进 onSubmit」；校验类 toast（onSubmit 之外）会红。
  for (const [name, src] of [['CreateService', service], ['CreateDeployment', deployment]] as const) {
    const submit = bodyOf(src, 'async function onSubmit(')
    assert.doesNotMatch(src.replace(submit, ''), /message\.error/, `${name}: message.error outside onSubmit would be a validation toast`)
    assert.match(submit, /catch \(e\) \{[\s\S]*?message\.error\(\(e as Error\)\.message\)/, `${name}: the API failure toast lives in the catch`)
    // onSubmit 体内恰好 1 处 message.error（就是 catch 里那一处）：往 try 开头加校验类 toast 会让它变 2
    assert.equal(submit.match(/message\.error/g)?.length, 1, `${name}: exactly one message.error inside onSubmit`)
  }
})

test('R-8: CreateService field rows align to the top so an error line does not push the neighbours down', () => {
  assert.doesNotMatch(service, /flex-wrap items-end/)
  assert.equal(service.match(/flex flex-wrap items-start gap-\[14px\]/g)?.length, 2)
})

test('B-2: pages no longer pass status themselves for FormField controls', () => {
  assert.doesNotMatch(service, /status=\{invalid/)
  assert.doesNotMatch(deployment, /status=\{invalid/)
})

test('B-3 / B-4: namespace fallback is a layout effect with deps; both pages guard onSubmit and keep busy after success', () => {
  // 这个 effect 的函数体里真的有 setValue('ns', …)，依赖数组紧跟其后（不跨到别的 effect）
  assert.match(
    deployment,
    /useLayoutEffect\(\(\) => \{(?:(?!useEffect\(|useLayoutEffect\()[\s\S])*?form\.setValue\('ns', defaultNs[\s\S]*?\}, \[defaultNs, nsKey, form\]\)/,
  )
  for (const [name, src] of [['CreateService', service], ['CreateDeployment', deployment]] as const) {
    const submit = bodyOf(src, 'async function onSubmit(')
    assert.match(submit, /if \(busy\) return\s+setBusy\(true\)/, `${name}: busy guard`)
    // 成功路径不放开 busy（800ms 跳转窗口内回车不能再次提交）：setBusy(false) 只在 catch 里（J-2）
    assert.doesNotMatch(submit.replace(/catch \(e\) \{[\s\S]*$/, ''), /setBusy\(false\)/, `${name}: success path must not reset busy`)
    assert.doesNotMatch(submit, /finally/, `${name}: no finally that would reset busy after success`)
    assert.match(submit, /catch \(e\) \{[\s\S]*?setBusy\(false\)/, `${name}: failure releases busy`)
  }
})

test('B-12 / B-13 / B-14: labels error lives inside the card; rows carry their number; delete button is an icon button', () => {
  const cardStart = service.indexOf('<Card className="mb-4">')
  const card = service.slice(cardStart, service.indexOf('</Card>', cardStart))
  assert.match(card, /<FieldError id=\{labelsErrorId\}>\{labelsError\}<\/FieldError>/, 'FieldError is inside the labels Card')
  assert.doesNotMatch(service, /name="labels"/, 'labels no longer go through a FormField that renders its error outside the card')
  // 每个具体的 <Input> 各自带行号 aria-label
  for (const src of [service, deployment]) {
    for (const label of ['标签键', '标签值']) {
      const el = elementAround(src, `aria-label={\`${label} \${i + 1}\`}`, 'Input')
      assert.match(el, /\{\.\.\.labelAria\}/, `行内输入展开 aria-invalid / aria-describedby`)
    }
  }
  assert.match(elementAround(service, 'aria-label={`标签键 ${i + 1}`}', 'Input'), /\{\.\.\.labelAria\}/, 'row inputs spread aria-invalid / aria-describedby')
  assert.match(elementAround(service, 'aria-label={`删除第 ${i + 1} 行标签`}', 'CdsButton'), /size="icon"/, 'the delete button itself is size="icon"')
  assert.doesNotMatch(service, /paddingInline: 0/)
  assert.match(elementAround(deployment, 'aria-label={`删除第 ${i + 1} 行标签`}', 'CdsButton'), /icon=\{<Trash2/, 'the delete button is an icon button')
})

test('B-15: the certificate dialog clears the private key on every way out and the key box opts out of spellcheck / autofill', () => {
  assert.match(certs, /function closeUpsert\(\) \{\s+setUpsertOpen\(false\)\s+setKeyPem\(''\)/)
  assert.doesNotMatch(certs, /setUpsertOpen\(false\); setRefreshTick/, 'success path closes through closeUpsert')
  assert.match(certs, /closeUpsert\(\); setRefreshTick\(\(t\) => t \+ 1\); onSaved\(\)/, 'success')
  const dialog = openingTagAround(certs, 'open={upsertOpen}', 'DialogModal')
  assert.match(dialog, /onCancel=\{closeUpsert\}/, 'dialog close (x / Esc / mask)')
  assert.match(dialog, /<CdsButton onClick=\{closeUpsert\}>取消<\/CdsButton>/, 'cancel button (footer prop)')
  // 切换集群 / 命名空间 / release：同一段重置里清私钥
  assert.match(bodyOf(certs, 'if (prevEnvKey !== envKey)'), /setUpsertOpen\(false\); setKeyPem\(''\)/, 'environment switch clears the key')
  assert.match(certs, /aria-label="证书私钥" spellCheck=\{false\} autoComplete="off"/)
})

test('N5: the two pages do not use ignoreReadonly (cancel buttons stay outside any ReadonlyDisabled subtree)', () => {
  assert.doesNotMatch(service, /ignoreReadonly/)
  assert.doesNotMatch(deployment, /ignoreReadonly/)
})
