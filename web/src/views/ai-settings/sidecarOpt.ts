// Base UI Select 把空字符串当「未选择」，「跟随默认」选项用哨兵值表示，进出时与原来的 '' 互换
export const DEFAULT_OPT = '__default__'
export const toOpt = (v: string | undefined) => v || DEFAULT_OPT
export const fromOpt = (v: string | null) => (!v || v === DEFAULT_OPT ? undefined : v)
