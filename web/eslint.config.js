import js from '@eslint/js'
import globals from 'globals'
import reactHooks from 'eslint-plugin-react-hooks'
import reactRefresh from 'eslint-plugin-react-refresh'
import tseslint from 'typescript-eslint'
import { defineConfig, globalIgnores } from 'eslint/config'

const cdsRestrictedSyntax = [
  {
    selector: "JSXOpeningElement[name.name='Descriptions']:has(JSXAttribute[name.name='bordered'])",
    message: '禁止使用 <Descriptions bordered>（违反 CDS 4.0 单闭合边框规则），请统一改用 <CdsMetaGrid>。',
  },
  {
    selector:
      "Property[key.name='fontWeight']:matches([value.value=700], [value.value=800], [value.value=/^(700|800|bold)$/])",
    message: 'CDS 4.0 暗色视网膜防光渗规范：正文最高字重为 600（var(--cds-wght-semibold)）；展示大字请使用 var(--cds-wght-display-strong)，禁止字面量 700 / 800 / bold。',
  },
  {
    selector:
      ":matches(Property[key.name='fontSize'], JSXAttribute[name.name='fontSize']):matches([value.value=/^\\d+\\.5(px)?$/], [value.raw=/^\\d+\\.5$/])",
    message: 'CDS 4.0 排版规范：请使用整数字号（>= 11px），禁止使用 .5px 半像素字号以免产生亚像素模糊。',
  },
  {
    selector:
      "ObjectExpression:has(Property[key.name=/^(background|backgroundColor)$/][value.value=/var\\(--cds-surface/]) > Property[key.name='color'][value.value=/^#[0-9a-fA-F]{3,8}$/]",
    message:
      '禁止在同一样式对象中混用随主题翻转的 var(--cds-surface-*) 背景与硬编码 #hex 前景色（浅色模式下将不可读），请改用 var(--cds-text-*) 等语义色令牌。',
  },
  {
    selector:
      "JSXOpeningElement[name.name=/^(Button|CdsButton|ZwButton|IconButton|InputGroupButton)$/][selfClosing=true]:not(:has(JSXAttribute[name.name=/^aria-label(ledby)?$/])):not(:has(JSXSpreadAttribute))",
    message: '自闭合纯图标 <Button /> 必须显式提供 aria-label 以保障无障碍读屏（Tooltip / title 不能替代）。',
  },
  {
    // shadcn 写法：<Button size="icon"><X /></Button> 有子节点，不是自闭合，同样必须有 aria-label
    selector:
      "JSXOpeningElement[name.name=/^(Button|CdsButton|ZwButton|IconButton|InputGroupButton)$/]:has(JSXAttribute[name.name='size']:matches([value.value='icon'], [value.expression.value='icon'])):not(:has(JSXAttribute[name.name=/^aria-label(ledby)?$/])):not(:has(JSXSpreadAttribute))",
    message: 'size="icon" 的图标按钮（含有子节点的写法）必须显式提供 aria-label 以保障无障碍读屏（Tooltip / title 不能替代）。',
  },
  // #4 / #5 / #6 的 Tailwind className 扩展（DESIGN §4.2）：只检查 className 属性与 cn()/cva()/clsx() 实参里的字符串
  ...['Literal[value', 'TemplateElement[value.raw'].flatMap((lit) =>
    ['JSXAttribute[name.name=/^(className|class|classNames|.*ClassName)$/]', 'CallExpression[callee.name=/^(cn|cva|clsx|twMerge|cx|tw)$/]'].flatMap((scope) => [
      {
        selector: `${scope} ${lit}=/(^|[\\s:!])font-(bold|extrabold|black|\\[(weight:|number:)?[789]\\d\\d\\])!?(\\s|$)/]`,
        message: 'CDS 4.0 暗色视网膜防光渗规范：正文最高字重为 600（请用 font-semibold）；展示大字请用语义令牌 font-display-strong，禁止 font-bold / font-extrabold / font-black / font-[700..999]。',
      },
      {
        selector: `${scope} ${lit}=/(^|[\\s:!])text-\\[\\d+\\.5(px)?\\]/]`,
        message: 'CDS 4.0 排版规范：禁止 .5px 半像素字号（如 text-[11.5px]），请使用整数字号（>= 11px）。',
      },
      {
        selector: `${scope} ${lit}=/^(?=[\\s\\S]*bg-\\[var\\(--cds-surface)(?=[\\s\\S]*text-\\[#[0-9a-fA-F]{3,8}\\])/]`,
        message: '禁止同一 className 中混用随主题翻转的 bg-[var(--cds-surface-*)] 与硬编码 text-[#hex]，请改用 text-foreground 或 var(--cds-text-*)。',
      },
      {
        selector: `${scope} ${lit}=/(^|[\\s:!])rounded-\\[var\\(--radius-(xs|sm|md|lg|xl|2xl|3xl)\\)\\]!?(\\s|$)/]`,
        message: '禁止使用绕过密度的 rounded-[var(--radius-*)]，请改用 rounded-cds-xs / rounded-cds-sm / rounded-cds / rounded-cds-lg。',
      },
    ]),
  ),
  {
    // #8 扩大（A4）：<ReadonlyDisabled> 子树里任何组件的 disabled={表达式} 都必须以 `|| undefined` 结尾（或字面量 true）。
    // 显式 disabled={false} 会覆盖 ReadonlyContext，`disabled={busy}` / `disabled={!a || !b}` 在 busy=false 时会解除只读禁用。
    // 只看词法子树（同一文件内被 <ReadonlyDisabled> 包住的 JSX）；经 props 传入的子组件看不到，由审查把关。
    selector:
      "JSXElement:has(> JSXOpeningElement[name.name='ReadonlyDisabled']) JSXOpeningElement:matches([name.name=/^[A-Z]/], [name.type='JSXMemberExpression'][name.object.name=/^[A-Z]/], [name.type='JSXMemberExpression'][name.object.type='JSXMemberExpression']) > JSXAttribute[name.name='disabled'] > JSXExpressionContainer:not(:has(> LogicalExpression[operator='||'][right.type='Identifier'][right.name='undefined'])):not(:has(> Literal[value=true]))",
    message:
      '<ReadonlyDisabled> 子树内 disabled={表达式} 必须以 `|| undefined` 结尾（如 disabled={busy || undefined}）：布尔 false 会覆盖 ReadonlyContext，只读账号越权可点。',
  },
  {
    selector:
      "Program:has(JSXOpeningElement[name.name='ReadonlyDisabled']) JSXOpeningElement[name.name=/^(Switch|Input|Textarea|ZwInput|ZwTextarea|NumberInput|Select|Combobox|Checkbox|RadioGroup|CdsButton|ZwButton|Button|Slider|DateRangePicker|SearchInput|PasswordInput|DropdownMenuItem|InputNumber|Radio|DatePicker|RangePicker)$/]:has(JSXAttribute[name.name='disabled'] > JSXExpressionContainer > UnaryExpression[operator='!'])",
    message:
      '在包含 <ReadonlyDisabled> 的视图中，表单控件传入布尔 false（如 disabled={!cond}）会覆盖 ReadonlyContext 导致只读账号越权可点；请改为 disabled={!cond || undefined}。',
  },
  {
    selector:
      "JSXOpeningElement:matches(:has(JSXAttribute[name.name='className'][value.value=/(^|\\s)cds-grid-collapse(\\s|$)/]), :has(JSXAttribute[name.name='className'] TemplateElement[value.raw=/(^|\\s)cds-grid-collapse(\\s|$)/])):not(:has(JSXAttribute[name.name='data-open']))",
    message:
      '.cds-grid-collapse 必须显式传入 data-open="true" | "false"（global.css 依赖 [data-open="true"] 解锁 opacity 与 1fr，写 .is-open 会永久隐身）。',
  },
  {
    selector:
      "JSXElement:has(> JSXOpeningElement > JSXAttribute[name.name='className']:matches([value.value=/(^|\\s)cds-grid-collapse(\\s|$)/], :has(TemplateElement[value.raw=/(^|\\s)cds-grid-collapse(\\s|$)/]))):not(:has(> JSXElement > JSXOpeningElement > JSXAttribute[name.name='className']:matches([value.value=/(^|\\s)cds-grid-collapse-inner(\\s|$)/], :has(TemplateElement[value.raw=/(^|\\s)cds-grid-collapse-inner(\\s|$)/]))))",
    message:
      '.cds-grid-collapse 的直接子元素必须为 <div className="cds-grid-collapse-inner"> 以提供 min-height: 0 与 overflow: hidden。',
  },
  {
    selector:
      "JSXElement:has(> JSXOpeningElement:not(:has(JSXAttribute[name.name='data-visible'])) > JSXAttribute[name.name='className']:matches([value.value=/(^|\\s)ai-hover-actions(\\s|$)/], :has(TemplateElement[value.raw=/(^|\\s)ai-hover-actions(\\s|$)/]))):not(JSXElement:has(> JSXOpeningElement > JSXAttribute[name.name='className']:matches([value.value=/(^|\\s)ai-hover-host(\\s|$)/], :has(TemplateElement[value.raw=/(^|\\s)ai-hover-host(\\s|$)/]))) JSXElement)",
    message:
      '.ai-hover-actions 必须置于 .ai-hover-host 祖先元素内（或显式传入 data-visible），禁止使用无对应 CSS 选择器的伪宿主类名。',
  },
  {
    selector:
      "JSXOpeningElement:matches([name.name=/^(input|textarea|Input|Textarea|ZwInput|ZwTextarea|NumberInput|CommandInput|ComboboxInput|AutoComplete|SearchInput|PasswordInput|InputGroupInput)$/], [name.object.name='Input'][name.property.name='TextArea'], [name.type='JSXMemberExpression'][name.property.name='Input']) > JSXAttribute[name.name='onKeyDown'] :matches(ArrowFunctionExpression, FunctionExpression):has(Literal[value='Enter']):matches(:not(:has(Identifier[name='isComposing'])), :not(:has(Literal[value=229])))",
    message:
      '输入框 onKeyDown 响应 Enter 提交前必须先拦截中文输入法组词态（if (e.nativeEvent.isComposing || e.keyCode === 229) return）。',
  },
  {
    selector:
      "CallExpression:has(> MemberExpression.callee[property.name=/^(sort|reverse)$/]:matches(:has(> ArrayExpression.object:has(> SpreadElement)), :has(> CallExpression.object[arguments.length<=1]:has(> MemberExpression.callee[property.name='slice']))))",
    message:
      '请使用 ES2023 非变异方法 toSorted() / toReversed()，替代 [...arr].sort() / arr.slice().sort() 等拷贝后原地变异写法。',
  },
]

// N7 固定刻度（DESIGN §4.2）：h-8 / min-h-8 / h-[24px] / text-sm / text-2xl / text-[13px] / rounded-md / rounded-t-md / rounded-[6px]，
// 以及绕过密度的固定像素圆角令牌 rounded-[var(--radius-md)]；`!` 重要性后缀同样命中。min-h-0 / h-px 等不是刻度，放行。
// 已知限制（不做类型分析）：className 由变量 / 条件表达式的其它分支传入、字符串拼接、同一 cn() 里分开的两个实参，lint 看不到。
// 内边距 / 间距（px-* py-* gap-*）与图标 size-N 不在范围内。
const N7_FIXED_SCALE =
  '(^|[\\s:!])((min-|max-)?h-(0\\.\\d+|[1-9]\\d*(\\.\\d+)?|\\[\\d+(\\.\\d+)?px\\])|text-(xs|sm|base|lg|xl|[2-9]xl)|rounded(-(t|b|l|r|s|e|tl|tr|bl|br))?-(sm|md|lg|xl|2xl|3xl)|rounded-\\[(\\d+(\\.\\d+)?px|var\\(--radius-(xs|sm|md|lg|xl|2xl|3xl)\\))\\]|text-\\[\\d+(\\.\\d+)?px\\])!?(\\s|$)'
const N7_MESSAGE =
  'components/ui/** 禁止固定刻度（h-8、text-sm、rounded-md、rounded-[var(--radius-md)] 等，门禁 N7）：请改用 h-[var(--cds-h-control)] / text-body / rounded-cds(-sm|-xs|-lg) 等随密度变化的令牌写法。'

export default defineConfig([
  globalIgnores(['dist']),
  {
    files: ['**/*.{ts,tsx}'],
    extends: [
      js.configs.recommended,
      tseslint.configs.recommended,
      reactHooks.configs.flat.recommended,
      reactRefresh.configs.vite,
    ],
    languageOptions: {
      globals: globals.browser,
    },
    rules: {
      'no-restricted-globals': [
        'error',
        {
          name: 'confirm',
          message: '禁止使用原生 confirm，请统一使用 <ConfirmationDialog> 或 useCdsConfirm()。',
        },
        {
          name: 'alert',
          message: '禁止使用原生 alert，请使用 toast（sonner）或 <ConfirmationDialog>。',
        },
      ],
      'no-restricted-properties': [
        'error',
        {
          object: 'window',
          property: 'confirm',
          message: '禁止使用 window.confirm，请统一使用 <ConfirmationDialog> 或 useCdsConfirm()。',
        },
        {
          object: 'window',
          property: 'alert',
          message: '禁止使用 window.alert，请使用 toast（sonner）或 <ConfirmationDialog>。',
        },
        {
          object: 'Modal',
          property: 'confirm',
          message: '禁止使用 Modal.confirm，请统一使用 <ConfirmationDialog> 或 useCdsConfirm()。',
        },
      ],
      'no-restricted-syntax': ['error', ...cdsRestrictedSyntax],
    },
  },
  {
    files: ['src/**/*.{ts,tsx}'],
    ignores: ['src/lib/clipboard.ts'],
    rules: {
      'no-restricted-syntax': [
        'error',
        ...cdsRestrictedSyntax,
        {
          selector:
            "CallExpression[callee.property.name='writeText'][callee.object.property.name='clipboard']",
          message:
            '禁止直接调用 navigator.clipboard.writeText，请统一使用 src/lib/clipboard.ts 的 copyText() 以兼容 HTTP 与无剪贴板环境。',
        },
      ],
    },
  },
  {
    files: ['src/views/**/*.{ts,tsx}'],
    rules: {
      'no-restricted-syntax': [
        'error',
        ...cdsRestrictedSyntax,
        {
          selector:
            "CallExpression[callee.property.name='writeText'][callee.object.property.name='clipboard']",
          message:
            '禁止直接调用 navigator.clipboard.writeText，请统一使用 src/lib/clipboard.ts 的 copyText() 以兼容 HTTP 与无剪贴板环境。',
        },
        {
          selector:
            "CallExpression[callee.name='useApi'] CallExpression[callee.object.name='Promise'][callee.property.name='resolve']",
          message:
            '禁止在视图 useApi 中传入 Promise.resolve(...) 假兑现（会引发空态闪烁），请改用 { enabled, resetKey } 选项。',
        },
      ],
    },
  },
  {
    // N1：全仓禁止 antd 家族。没有 ignores、没有清单、没有路径豁免（DESIGN.md §4.2；require() 由 scripts/no-antd.mjs 补）。
    files: ['**/*.{ts,tsx,js,jsx,mjs,cjs}'],
    rules: {
      'no-restricted-imports': [
        'error',
        {
          patterns: [
            {
              group: ['antd', 'antd/*', '@ant-design/*', '@rc-component/*', 'rc-*'],
              message: '禁止导入 antd 家族（门禁 N1）：请使用 components/ui 的 shadcn 原语与 lucide-react。',
            },
          ],
        },
      ],
    },
  },
  {
    // N7：components/ui/** 与 features/zhiwei/ui/** 禁止固定刻度，必须经 --cds-h-control* / --cds-radius / --cds-font-size-* 等令牌引用（DESIGN.md §1.2）。
    files: ['src/components/ui/**/*.{ts,tsx}', 'src/features/zhiwei/ui/**/*.{ts,tsx}'],
    rules: {
      'no-restricted-syntax': [
        'error',
        ...cdsRestrictedSyntax,
        {
          selector:
            "CallExpression[callee.property.name='writeText'][callee.object.property.name='clipboard']",
          message:
            '禁止直接调用 navigator.clipboard.writeText，请统一使用 src/lib/clipboard.ts 的 copyText() 以兼容 HTTP 与无剪贴板环境。',
        },
        // .tsx 里只查 className 类属性与 cn()/cva()/clsx()/twMerge()/cx()/tw() 实参，不再误伤普通中文字符串（"选择 h-1 标签"）；
        // 常量传 className 的写法由 tests/cdsTokensContract.test.ts 对 ui/** 全部「像类名的字符串」整体扫描兜底。
        ...['Literal[value', 'TemplateElement[value.raw'].flatMap((lit) =>
          ['JSXAttribute[name.name=/^(className|class|classNames|.*ClassName)$/]', 'CallExpression[callee.name=/^(cn|cva|clsx|twMerge|cx|tw)$/]'].map((scope) => ({
            selector: `${scope} ${lit}=/${N7_FIXED_SCALE}/]`,
            message: N7_MESSAGE,
          })),
        ),
      ],
    },
  },
  {
    // ui/** 下的 .ts（control-styles.ts、button-variants.ts 等类名常量文件）：任意字符串都按类名检查
    files: ['src/components/ui/**/*.ts', 'src/features/zhiwei/ui/**/*.ts'],
    rules: {
      'no-restricted-syntax': [
        'error',
        ...cdsRestrictedSyntax,
        {
          selector:
            "CallExpression[callee.property.name='writeText'][callee.object.property.name='clipboard']",
          message:
            '禁止直接调用 navigator.clipboard.writeText，请统一使用 src/lib/clipboard.ts 的 copyText() 以兼容 HTTP 与无剪贴板环境。',
        },
        { selector: `Literal[value=/${N7_FIXED_SCALE}/]`, message: N7_MESSAGE },
        { selector: `TemplateElement[value.raw=/${N7_FIXED_SCALE}/]`, message: N7_MESSAGE },
      ],
    },
  },
])
