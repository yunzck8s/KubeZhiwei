package service

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

// DefaultScheduleTimezone 定时任务默认时区
const DefaultScheduleTimezone = "Asia/Shanghai"

// maxCronSearchYears NextRun 最大前瞻年限（覆盖闰年与百年非闰年周期）
const maxCronSearchYears = 8

// CronSchedule 解析后的标准 5 段 Cron 表达式（支持可选 CRON_TZ=<tz> 前缀与 Vixie DOM/DOW OR 语义）
type CronSchedule struct {
	Raw      string
	Timezone string
	Location *time.Location

	minutes uint64
	hours   uint32
	dom     uint32
	months  uint16
	dow     uint8
	domWild bool
	dowWild bool
}

var cronMonthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var cronDOWNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// LoadScheduleLocation 加载定时任务时区；空串默认回退至 Asia/Shanghai
func LoadScheduleLocation(tz string) (*time.Location, error) {
	name := strings.TrimSpace(tz)
	if name == "" {
		name = DefaultScheduleTimezone
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("无效时区 %q: %w", name, err)
	}
	return loc, nil
}

// ParseCron 解析标准 5 段 Cron 表达式（分 时 日 月 周），支持可选前导 CRON_TZ=<tz>。
func ParseCron(expr string) (*CronSchedule, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, fmt.Errorf("cron 表达式不能为空")
	}

	fields := strings.Fields(trimmed)
	sched := &CronSchedule{Raw: trimmed}

	if len(fields) > 0 && strings.HasPrefix(fields[0], "CRON_TZ=") {
		tzName := strings.TrimSpace(strings.TrimPrefix(fields[0], "CRON_TZ="))
		if tzName == "" {
			return nil, fmt.Errorf("CRON_TZ 不能为空")
		}
		loc, err := time.LoadLocation(tzName)
		if err != nil {
			return nil, fmt.Errorf("CRON_TZ 时区无效 %q: %w", tzName, err)
		}
		sched.Timezone = tzName
		sched.Location = loc
		fields = fields[1:]
	}

	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 表达式须包含 5 个字段（分 时 日 月 周），实际 %d 个", len(fields))
	}

	minMask, _, err := parseCronField(fields[0], 0, 59, false, nil)
	if err != nil {
		return nil, fmt.Errorf("分钟字段无效 %q: %w", fields[0], err)
	}
	hourMask, _, err := parseCronField(fields[1], 0, 23, false, nil)
	if err != nil {
		return nil, fmt.Errorf("小时字段无效 %q: %w", fields[1], err)
	}
	domMask, domWild, err := parseCronField(fields[2], 1, 31, false, nil)
	if err != nil {
		return nil, fmt.Errorf("日期字段无效 %q: %w", fields[2], err)
	}
	monthMask, _, err := parseCronField(fields[3], 1, 12, false, cronMonthNames)
	if err != nil {
		return nil, fmt.Errorf("月份字段无效 %q: %w", fields[3], err)
	}
	dowMask, dowWild, err := parseCronField(fields[4], 0, 6, true, cronDOWNames)
	if err != nil {
		return nil, fmt.Errorf("星期字段无效 %q: %w", fields[4], err)
	}

	sched.minutes = minMask
	sched.hours = uint32(hourMask)
	sched.dom = uint32(domMask)
	sched.months = uint16(monthMask)
	sched.dow = uint8(dowMask)
	sched.domWild = domWild
	sched.dowWild = dowWild
	return sched, nil
}

func parseCronField(raw string, minVal, maxVal int, wrapSeven bool, names map[string]int) (uint64, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false, fmt.Errorf("字段为空")
	}
	isWild := raw == "*"
	parseMax := maxVal
	if wrapSeven {
		parseMax = 7
	}

	var mask uint64
	for _, part := range strings.Split(raw, ",") {
		if part == "" {
			return 0, false, fmt.Errorf("存在空列表项")
		}
		step := 1
		rangePart := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangePart = part[:idx]
			stepStr := part[idx+1:]
			if rangePart == "" || stepStr == "" || strings.ContainsRune(stepStr, '/') {
				return 0, false, fmt.Errorf("步长语法无效: %q", part)
			}
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return 0, false, fmt.Errorf("步长须为正整数: %q", stepStr)
			}
			step = n
		}

		var start, end int
		switch {
		case rangePart == "*":
			start, end = minVal, parseMax
		case strings.IndexByte(rangePart, '-') >= 0:
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 || bounds[0] == "" || bounds[1] == "" {
				return 0, false, fmt.Errorf("范围语法无效: %q", rangePart)
			}
			a, err := parseCronAtom(bounds[0], minVal, parseMax, names)
			if err != nil {
				return 0, false, err
			}
			b, err := parseCronAtom(bounds[1], minVal, parseMax, names)
			if err != nil {
				return 0, false, err
			}
			if a > b {
				return 0, false, fmt.Errorf("范围起止倒置: %d > %d", a, b)
			}
			start, end = a, b
		default:
			v, err := parseCronAtom(rangePart, minVal, parseMax, names)
			if err != nil {
				return 0, false, err
			}
			start = v
			if strings.IndexByte(part, '/') >= 0 {
				end = parseMax
			} else {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			bit := v
			if wrapSeven && bit == 7 {
				bit = 0
			}
			mask |= uint64(1) << uint(bit)
		}
	}
	return mask, isWild, nil
}

func parseCronAtom(token string, minVal, maxVal int, names map[string]int) (int, error) {
	if names != nil {
		if v, ok := names[strings.ToLower(token)]; ok {
			if v < minVal || v > maxVal {
				return 0, fmt.Errorf("值 %q 超出范围 [%d,%d]", token, minVal, maxVal)
			}
			return v, nil
		}
	}
	v, err := strconv.Atoi(token)
	if err != nil {
		return 0, fmt.Errorf("非有效整数 %q", token)
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("值 %d 超出范围 [%d,%d]", v, minVal, maxVal)
	}
	return v, nil
}

func (c *CronSchedule) effectiveLocation(loc *time.Location) *time.Location {
	if c != nil && c.Location != nil {
		return c.Location
	}
	if loc != nil {
		return loc
	}
	def, _ := LoadScheduleLocation("")
	return def
}

func (c *CronSchedule) dayMatches(t time.Time) bool {
	domMatch := (c.dom & (uint32(1) << uint(t.Day()))) != 0
	dowMatch := (c.dow & (uint8(1) << uint(t.Weekday()))) != 0
	// Vixie cron 语义：日与周均受限（均非 *）时取并集 OR，否则取交集 AND
	if !c.domWild && !c.dowWild {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// Matches 判断给定时间（取其所在分钟壁钟）是否命中该 Cron 规则
func (c *CronSchedule) Matches(t time.Time) bool {
	if c == nil {
		return false
	}
	if (c.months & (uint16(1) << uint(t.Month()))) == 0 {
		return false
	}
	if !c.dayMatches(t) {
		return false
	}
	if (c.hours & (uint32(1) << uint(t.Hour()))) == 0 {
		return false
	}
	return (c.minutes & (uint64(1) << uint(t.Minute()))) != 0
}

// NextRun 计算严格晚于 from 的下一次触发时间；超出前瞻上限（如 2 月 31 日）返回零值 time.Time{}
func (c *CronSchedule) NextRun(from time.Time, loc *time.Location) time.Time {
	if c == nil {
		return time.Time{}
	}
	effLoc := c.effectiveLocation(loc)
	// 从严格晚于 from 的下一个整分钟开始扫描（用 Duration 截断秒与纳秒以安全跨过夏令时回拨）
	base := from.In(effLoc)
	cur := base.Add(-time.Duration(base.Second())*time.Second - time.Duration(base.Nanosecond())).Add(time.Minute)
	if !cur.After(from) {
		cur = cur.Add(time.Minute)
	}
	limit := base.AddDate(maxCronSearchYears, 0, 0)

	for !cur.After(limit) {
		if (c.months & (uint16(1) << uint(cur.Month()))) == 0 {
			next := time.Date(cur.Year(), cur.Month()+1, 1, 0, 0, 0, 0, effLoc)
			if !next.After(cur) {
				next = cur.Add(time.Minute)
			}
			cur = next
			continue
		}
		if !c.dayMatches(cur) {
			next := time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, effLoc)
			if !next.After(cur) {
				next = cur.Add(time.Minute)
			}
			cur = next
			continue
		}
		if (c.hours & (uint32(1) << uint(cur.Hour()))) == 0 {
			// 用 Duration 前进至整点，避免 DST 回拨/夏令时跳小时引起重复或死循环
			step := time.Duration(60-cur.Minute()) * time.Minute
			if step <= 0 {
				step = time.Hour
			}
			cur = cur.Add(step)
			continue
		}
		if (c.minutes & (uint64(1) << uint(cur.Minute()))) == 0 {
			cur = cur.Add(time.Minute)
			continue
		}
		if cur.After(from) {
			return cur
		}
		cur = cur.Add(time.Minute)
	}
	return time.Time{}
}

// NextRuns 连续计算最多 count 次未来触发时间（始终返回非 nil 切片）
func (c *CronSchedule) NextRuns(from time.Time, loc *time.Location, count int) []time.Time {
	if count <= 0 {
		return []time.Time{}
	}
	out := make([]time.Time, 0, count)
	if c == nil {
		return out
	}
	cur := from
	for i := 0; i < count; i++ {
		next := c.NextRun(cur, loc)
		if next.IsZero() {
			break
		}
		out = append(out, next)
		cur = next
	}
	return out
}

// PreviewCronRuns 解析表达与时区并返回未来最多 count 次预览时间
func PreviewCronRuns(expr, tz string, from time.Time, count int) ([]time.Time, string, error) {
	sched, err := ParseCron(expr)
	if err != nil {
		return []time.Time{}, "", err
	}
	loc, err := LoadScheduleLocation(tz)
	if err != nil {
		return []time.Time{}, "", err
	}
	effLoc := sched.effectiveLocation(loc)
	effTZ := effLoc.String()
	if sched.Timezone != "" {
		effTZ = sched.Timezone
	} else if strings.TrimSpace(tz) != "" {
		effTZ = strings.TrimSpace(tz)
	}
	if count <= 0 {
		count = 5
	}
	if count > 20 {
		count = 20
	}
	return sched.NextRuns(from, effLoc, count), effTZ, nil
}
