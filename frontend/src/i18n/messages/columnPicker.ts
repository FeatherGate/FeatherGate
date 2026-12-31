import { defineMessages } from '../core.ts'

export const columnPickerText = defineMessages({
  heading: ['请求日志显示列', 'Request log columns'],
  help: [
    '与请求日志页的“显示列”同步，勾选后立即生效。取消“单列重试次数”时，有重试的请求会在结果下显示次数。隐藏列不会改变日志记录或计费。',
    'Changes apply immediately to Columns on the request log page. With separate retries off, the outcome shows any retries. Hiding columns does not affect logging or billing.',
  ],
  toggle: ['显示列', 'Columns'],
  basic: ['基本信息', 'Basics'],
  performance: ['性能', 'Performance'],
  usage: ['用量与费用', 'Usage and cost'],
  diagnostics: ['诊断', 'Diagnostics'],
  scope: ['仅在当前浏览器生效。详情始终显示。', 'Applies to this browser only. Details always stay visible.'],
  saveFailed: ['列设置未保存，刷新后将还原。', 'Columns not saved. Reloading will undo changes.'],
  minimum: ['至少保留一列。', 'Keep at least one column.'],
  reset: ['恢复默认', 'Restore defaults'],
})
