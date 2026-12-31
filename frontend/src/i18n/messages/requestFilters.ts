import { defineMessages } from '../core.ts'

export const logText = defineMessages({
  scope: ['时间与来源', 'Time and source'],
  routing: ['密钥与线路', 'Keys and routing'],
  outcome: ['模型与结果', 'Model and outcome'],
  endpointHelp: ['更改端点会立即应用当前所有筛选条件。', 'Changing the endpoint immediately applies all current filters.'],
  fallback: ['重试', 'Retries'],
  fallbackHelp: ['统计首次尝试后的额外尝试，包括在同一条线路上重试和切换到备用线路。最终成功的请求也可能有重试。', 'Counts attempts after the first, including retries on the same route and switches to another route. The request can still succeed.'],
  guide: ['如何读懂请求指标', 'How to read request metrics'],
  optionFailure: ['部分筛选选项未能加载。已选条件仍有效。', 'Some filter choices could not be loaded. Your existing filters still apply.'],
  retry: ['重新读取选项', 'Reload options'],
})
