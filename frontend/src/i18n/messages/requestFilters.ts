import { defineMessages } from '../core.ts'

export const logText = defineMessages({
  intro: ['按{zone}显示请求时间。打开详情可查看每次尝试和最终结果。', 'Times are shown in {zone}. Open details to inspect each attempt and the final outcome.'],
  scope: ['时间与来源', 'Time and source'],
  routing: ['密钥与线路', 'Keys and routing'],
  outcome: ['模型与结果', 'Model and outcome'],
  startHelp: ['按请求开始时间筛选，包含这一时刻。时间使用上方的显示时区。', 'Include requests that started at or after this time in the display time zone.'],
  endHelp: ['默认包含这一时刻。勾选“不含结束时间”后，只看在它之前开始的请求。统计页传来的时间范围会保留原来的边界。', 'Includes this instant unless you select Exclude end time. Links from Usage preserve the original time boundaries.'],
  sourceHelp: ['区分通过外部 API 发起的请求和在控制台 Playground 发起的测试。', 'Distinguish calls from API clients from tests made through the console Playground.'],
  endpointHelp: ['按网关接口区分调用，例如发起对话或读取已有响应。更改端点会立即应用当前所有筛选条件。', 'Filter by gateway operation, such as starting a chat or retrieving a response. Changing this field immediately applies all current filters.'],
  keyHelp: ['按下游密钥的 ID 查询。来自统计页的历史名称会单独显示在已应用条件中。', 'Filter by downstream key ID. A recorded name from Usage appears as a separate applied filter.'],
  groupHelp: ['查找通过指定模型组发起的调用。直接用线路别名发出的请求不属于模型组。', 'Show calls made using this model group. Calls to individual route aliases do not belong to a group.'],
  routeHelp: ['按请求最终记录的线路 ID 筛选。要查看之前尝试过的线路，请打开请求详情。', 'Filter by the recorded final route ID. Earlier attempts are shown in request details.'],
  providerHelp: ['按最终记录的供应商 ID 查询。只剩 ID 的选项表示当前目录里没有对应的名称。', 'Filter by the final provider ID. An ID by itself means the current catalog has no matching name.'],
  fallback: ['重试', 'Retries'],
  fallbackHelp: ['统计首次尝试后的额外尝试，包括在同一条线路上重试和切换到备用线路。最终成功的请求也可能有重试。', 'Counts attempts after the first, including retries on the same route and switches to another route. The request can still succeed.'],
  httpHelp: ['按请求记录的 HTTP 状态码筛选。流式输出即使返回 200 也可能中断，判断是否完成请同时看结果。', 'Filter by the recorded HTTP status. A stream can be interrupted after HTTP 200, so also check the outcome.'],
  modelHelp: ['填写客户端请求中的模型名，例如模型组名称或公开线路别名。实际发送给供应商的模型名可能不同。', 'Use the name the client requested, such as a group name or public route alias. The provider may receive a different model name.'],
  guide: ['如何读懂请求指标', 'How to read request metrics'],
  timingHelp: ['耗时覆盖整个请求。流式 TTFT 记录等到首次有效输出的时间，可能先收到推理或工具调用。要看第一段正文的时间，请打开详情查看首文字。', 'Duration covers the whole request. Streaming TTFT measures time to first meaningful output, which may be reasoning or a tool call. Check first text in the details for the first visible words.'],
  optionFailure: ['部分筛选选项未能加载。已选条件仍有效。', 'Some filter choices could not be loaded. Your existing filters still apply.'],
  retry: ['重新读取选项', 'Reload options'],
})
