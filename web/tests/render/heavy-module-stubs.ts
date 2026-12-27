// 渲染测试里 node 加载不了的重依赖，换成空壳（副作用模块：必须在动态 import 被测页面之前 import 它）。
// - .css：node 不认（PodTerminal 引入 xterm.css）；
// - @xterm/xterm、@xterm/addon-fit：浏览器版，node 下没有 Terminal 等导出；
// - components/YamlEditor：依赖 monaco，换成只复刻只读判定的替身 yaml-editor-stub.tsx。
// 用这个的测试都不打开终端 / 真编辑器。
import { registerHooks } from 'node:module'
import { fileURLToPath, pathToFileURL } from 'node:url'

const YAML_EDITOR_STUB = pathToFileURL(fileURLToPath(new URL('./yaml-editor-stub.tsx', import.meta.url))).href
const XTERM_STUBS: Record<string, string> = {
  '@xterm/xterm': 'export class Terminal {}',
  '@xterm/addon-fit': 'export class FitAddon {}',
}

registerHooks({
  resolve(specifier, context, nextResolve) {
    const stub = XTERM_STUBS[specifier]
    if (stub) return { url: `data:text/javascript,${encodeURIComponent(stub)}`, format: 'module', shortCircuit: true }
    if (/components\/YamlEditor$/.test(specifier)) return { url: YAML_EDITOR_STUB, format: 'module', shortCircuit: true }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url.endsWith('.css')) return { format: 'module', source: 'export default {}', shortCircuit: true }
    return nextLoad(url, context)
  },
})