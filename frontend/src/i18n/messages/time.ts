import { defineMessages } from '../core.ts'

export const timeText = defineMessages({
  invalid: ['时间格式无效，请检查日期和时间。', 'Check the date and time.'],
  gap: ['{zone} 在该日期没有这个时刻，请选择有效时间。', 'This time does not exist in {zone} on that date. Choose a different time.'],
  overlap: ['{zone} 在该日期有两个相同的时刻，请切换到 UTC 后输入。', 'This time occurs twice in {zone}. Switch to UTC to enter the exact time.'],
})
