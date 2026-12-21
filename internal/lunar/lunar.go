// Package lunar 从 showtime_v2/lunar.c 移植，1900-01-31 ~ 2098 年逐日验证与 lunardate 一致。
package lunar

import (
	"fmt"
	"time"
)

var gan = [...]string{"甲", "乙", "丙", "丁", "戊", "己", "庚", "辛", "壬", "癸"}
var zhi = [...]string{"子", "丑", "寅", "卯", "辰", "巳", "午", "未", "申", "酉", "戌", "亥"}
var yue = [...]string{"正", "二", "三", "四", "五", "六", "七", "八", "九", "十", "冬", "腊"}
var digit = [...]string{"一", "二", "三", "四", "五", "六", "七", "八", "九", "十"}

func leapMonth(y int) int { return int((info[y-1900] >> 13) & 0xF) }

// 摊平一年：闰月在原位插入两次，返回月号与是否闰月。
func yearSeq(y int) ([]int, []bool) {
	lp := leapMonth(y)
	ms, leap := make([]int, 0, 13), make([]bool, 0, 13)
	for m := 1; m <= 12; m++ {
		ms = append(ms, m)
		leap = append(leap, false)
		if lp == m {
			ms = append(ms, m)
			leap = append(leap, true)
		}
	}
	return ms, leap
}

func monthDays(y, idx int) int {
	if (info[y-1900]>>uint(idx))&1 != 0 {
		return 30
	}
	return 29
}

// daysFromCivil 纯算法转「距 1970-01-01 的天数」，不受时区/夏令时影响。
func daysFromCivil(y, m, d int) int64 {
	if m <= 2 {
		y--
	}
	var era int64
	if y >= 0 {
		era = int64(y / 400)
	} else {
		era = int64((y - 399) / 400)
	}
	yoe := int64(y) - era*400
	mp := int64(m)
	if m > 2 {
		mp -= 3
	} else {
		mp += 9
	}
	doy := (153*mp+2)/5 + int64(d) - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

// FromSolar 返回农历年月日与是否闰月。
func FromSolar(sy, sm, sd int) (ly, lm, ld int, isLeap bool, ok bool) {
	off := daysFromCivil(sy, sm, sd) - daysFromCivil(1900, 1, 31)
	if off < 0 {
		return
	}
	y := 1900
	var ms []int
	var leaps []bool
	for {
		if y > 1900+len(info)-1 {
			return
		}
		ms, leaps = yearSeq(y)
		var total int64
		for i := range ms {
			total += int64(monthDays(y, i))
		}
		if off < total {
			break
		}
		off -= total
		y++
	}
	for i := range ms {
		days := int64(monthDays(y, i))
		if off < days {
			return y, ms[i], int(off) + 1, leaps[i], true
		}
		off -= days
	}
	return
}

func dayName(d int) string {
	switch {
	case d <= 10:
		return "初" + digit[d-1]
	case d < 20:
		return "十" + digit[d-11]
	case d == 20:
		return "二十"
	case d < 30:
		return "廿" + digit[d-21]
	default:
		return "三十"
	}
}

// Format 返回年柱字符串（如 "丙午年"）与月日（如 "闰九月廿六"）。
func Format(t time.Time) (string, string) {
	ly, lm, ld, leap, ok := FromSolar(t.Year(), int(t.Month()), t.Day())
	if !ok {
		return "", ""
	}
	gz, zz := (ly-4)%10, (ly-4)%12
	year := gan[gz] + zhi[zz] + "年"
	prefix := ""
	if leap {
		prefix = "闰"
	}
	return year, fmt.Sprintf("%s%s月%s", prefix, yue[lm-1], dayName(ld))
}
