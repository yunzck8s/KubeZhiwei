// tsconfig 未开启 resolveJsonModule，为按需动态引入的 JSON 资源补模块声明。
declare module '*/assets/kubernetes-1.31.0-definitions.json' {
  const value: { definitions: Record<string, unknown> }
  export default value
}
