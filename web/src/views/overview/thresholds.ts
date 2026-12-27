// 态势带的红黄绿阈值集中定义在此，不散落进 JSX——
// 「多久没备份算异常」「可用率低到多少算红」这类判断以后一定会被调整，得只有一处可改。
export const THRESHOLDS = {
  /** SLA 可用率（%）：低于 slaBad 判红，低于 slaWarn 判黄 */
  slaBad: 99,
  slaWarn: 99.9,
  /** 距上次成功备份超过该小时数判黄（日备场景留 2h 余量） */
  backupStaleHours: 26,
}
