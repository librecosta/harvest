# Harvest V2 即时采集

迁移 11 在原有 Collection Run 和 Work 上增加手动、预填执行来源、产品请求归属与共享 Work 引用。开发库继续使用 harvest_dev。该迁移停用已有的 Steam 新闻简报周期计划，保留 Provider 和结果。官方公告使用 steam.events。

## 产品接口

产品使用原有 Results Bearer。Center 根据该凭据及 Provider 查找产品与区域登记。所有路径位于 /internal/v2/product/{provider}。

| 方法与路径 | 行为 |
| --- | --- |
| POST /collection-requests | 请求已有来源的即时采集，或为未收录来源预填。返回 202、请求 ID、到期时间及每项状态。 |
| GET /collection-requests/{id} | 查询本区域请求的来源、运行 ID、实际请求条件、预算等待、复用与结果状态。 |
| GET /collection-requests/{id}/prefill?source=... | 读取本区域预填请求中指定来源的结果。各条件完成后可分别读取。 |
| POST /sync | 立即同步该 Provider 的调用方清单。成功返回 204。 |

请求字段为 execution、source_keys、kinds 和可选的 refresh。execution 支持 manual 和 prefill。manual 要求来源已在产品目录并提供实际采集项。prefill 默认 Steam Details 或 Web HTTP。Steam 使用实际中英文请求条件，优先匹配计划的条件。Web 的来源身份是 Origin，完整访问地址由产品保存。

单次最多 40 个来源，每个登记一小时最多发起 60 次请求。没有对应周期计划时，Steam Details 和 Assets 默认使用简中 CN、英文 US，Events 使用简中和英文，DNS 使用 Google Public DNS，其余请求可使用已授权的可用出口。一次执行窗口最长两小时，Players 使用当前 UTC 小时槽。请求 24 小时后到期，工作、运行和资料使用现有有界清理。

## 调度与读取

手动和预填直接生成现有 Worker 能领取的 Work。每个采集项使用一个 Run。共享的 Work 保留原来的可执行 Work ID、配额和请求次数。相同在途 Work 可复用及提前，默认复用六小时内的匹配成功工作。显式刷新可创建新工作。Players 在同小时只执行缺失的来源，即使请求显式刷新。周期和单次运行轮换领取，计划和即时工作使用相同的节点与网络策略。

预填存入现有结果存储，临时请求不加入产品目录。常规 Snapshot 和增量仍按来源清单授权。完成或部分完成的请求可读取其作用域内已取得的预填资料。保存业务对象后，产品同步目录并唤醒本区域 Consumer。Web 的即时补充素材在同一出口组有近期已采集 HTML 时复用页面证据，再获取素材。

运营网关可调用 GET /internal/v2/management/on-demand/runs 查询最近的手动和预填运行。每个运行仍使用现有详情、容量和诊断接口。未完成、失败或缺失采样保留真实状态。

Worker 会按 Work ID 记录出口连接、DNS、代理连接、TLS 握手、写请求、等待响应头和读响应体阶段的传输失败。阶段与耗时仅用于运行诊断，日志不包含 URL、请求内容或代理凭据。
