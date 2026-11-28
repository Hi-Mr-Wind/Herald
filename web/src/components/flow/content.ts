// 内容字典 —— 帮助面板 / 节点卡 / 参数面板 / 边标签对话框共用。
// 原则：正文照抄内容字典，可润色排版但不得删减语义；这里是唯一文案来源。
// 图标不在此处（emoji 已移除）：单色几何 SVG 图标见 icons.tsx，按类型键取用。
// DSL 语义权威：docs/specs/pipeline-dsl.md；边标签合法性：internal/flow/validate.go。
// 节点「输入 → 输出」形状权威：internal/flow/node.go（与 runner_test/send_test/loop_test 实测一致）。

// ---------------------------------------------------------------------------
// 14 类节点图鉴（名称、一句话、什么时候用）
// ---------------------------------------------------------------------------

export type NodeGuide = {
  /** DSL 类型键（NodeSpec.type）；图标按此键取自 icons.tsx。 */
  type: string;
  /** 中文名。 */
  zh: string;
  /** 一句话（节点卡片摘要，如 condition「真假走不同线」）。 */
  brief: string;
  /** 图鉴正文（hover title 的完整说明）。 */
  desc: string;
  /** 什么时候用（例：……）；没有例句的类型省略。 */
  use?: string;
};

export const NODE_GUIDE: NodeGuide[] = [
  {
    type: 'trigger',
    zh: '触发',
    brief: '工作流的起点',
    desc: '工作流的起点。调用 POST /v1/notify 且 route_id 指向本路由时，从这里开始执行。画布上固定一个，不需要配置。',
  },
  {
    type: 'condition',
    zh: '条件分支',
    brief: '真假走不同线',
    desc: '对消息做一次判断，成立走 true 线、不成立走 false 线。',
    use: '例：P1 告警发短信，其他发群。',
  },
  {
    type: 'switch',
    zh: '多路分支',
    brief: '按值匹配分支线',
    desc: '按表达式的值匹配多条分支线（线标签填可能的值），都不匹配走 default 线。',
    use: '例：按 payload.level 分 high/low 两路。',
  },
  {
    type: 'loop',
    zh: '循环',
    brief: '逐项跑循环体',
    desc: '对一个列表逐项执行"循环体"——循环体内画什么顺序就跑什么顺序（沿画的连线执行），全部完成后走 done 线。',
    use: '例：给 payload.recipients 里每个人发一条。',
  },
  {
    type: 'transform',
    zh: '数据变换',
    brief: '算值给下游用',
    desc: '算一个值存起来给下游用。',
    use: '例：把告警标题和级别拼成一行摘要。',
  },
  {
    type: 'template',
    zh: '模板渲染',
    brief: '模板生成文本',
    desc: '按模板生成一段文本（邮件正文/群消息内容），存入输出。',
  },
  {
    type: 'script',
    zh: '脚本',
    brief: 'JS 算出结果给下游',
    desc: '写一段 JS 函数体在只读沙箱里执行，return 的值就是节点输出（必须 JSON 可序列化）。能读 payload/variables/params/priority/target/item/index/nodes（深冻结只读）；纯计算，不提供 http/crypto 等能力；超时强制中断，输出不超过 64KB。',
    use: '例：统计 payload.items 的数量并拼装成一个对象给下游。',
  },
  {
    type: 'delay',
    zh: '延迟',
    brief: '等一会再继续',
    desc: '等待一段时间再继续。',
    use: '例：发出后 5 分钟再补一条提醒。',
  },
  {
    type: 'send',
    zh: '发送',
    brief: '真实发出通知',
    desc: '用指定渠道真实发出一条通知。勾选 await 则等发送结果再继续（失败走 error 线，可做备选链）；不勾选则发完立刻继续。',
  },
  {
    type: 'fanout',
    zh: '并行',
    brief: '多分支并行跑',
    desc: '同时触发多条分支并行执行。',
  },
  {
    type: 'merge',
    zh: '汇合',
    brief: '等分支全部完成',
    desc: '多条并行分支在此汇合，等所有分支完成后继续。',
  },
  {
    type: 'error-handler',
    zh: '错误处理',
    brief: '失败时补救',
    desc: '前面节点失败时（沿红色 error 线连进来）执行补救。',
    use: '例：主渠道失败 → 这里发备用渠道。',
  },
  {
    type: 'break',
    zh: '跳出循环',
    brief: '达成目的即收工',
    desc: '在循环体/兜底分支里跳出循环：可写条件（成立才跳出），不写=执行到即跳出。循环以提前成功的姿态收工（输出 broken:true）。',
    use: '例：重试循环里发送成功 → 跳出，不再重复发。',
  },
  {
    type: 'wait-until',
    zh: '定时等待',
    brief: '等到指定时刻再继续',
    desc: '等到指定时刻再继续，三选一：at（绝对时刻，2026-12-01 09:00:00 格式，兼容 RFC3339）、daily（HH:MM 每日固定时刻）、expr（表达式求值为时刻：字符串按上述格式/RFC3339，数字=unix 秒）；可选配 timezone 时区。到点继续并输出 {waited, until}。时刻在过去则立即通过。',
    use: '例：每天 09:00 汇总昨日告警再发日报；或 expr=payload.deadline 等到消息里指定的时刻。',
  },
];

export const nodeGuideByType: Record<string, NodeGuide> = Object.fromEntries(
  NODE_GUIDE.map((g) => [g.type, g]),
);

/** 完整说明（照抄内容字典的图鉴行，hover title 用）。 */
export function nodeFullText(g: NodeGuide): string {
  return `${g.type} ${g.zh}：${g.desc}${g.use ? ` ${g.use}` : ''}`;
}

// ---------------------------------------------------------------------------
// 14 类节点「输入 → 输出」卡片（输出形状来自 internal/flow/node.go 实现）
// ---------------------------------------------------------------------------

export type NodeIoField = {
  /** 输出字段引用路径的末段（拼在 nodes.<节点id>. 后；标量输出整体即 nodes.<节点id>）。 */
  path: string;
  /** 字段一句话。 */
  desc: string;
};

export type NodeIo = {
  type: string;
  /** 输入一句话。 */
  input: string;
  /** 输出一句话。 */
  output: string;
  /** 输出 JSON 形状示例（无固定输出的类型省略）。 */
  outJson?: string;
  /** 输出字段（上游提示逐个列出用）；标量输出为空数组。 */
  fields: NodeIoField[];
  /** 下游怎么引用这份输出。 */
  ref: string;
};

export const NODE_IO: NodeIo[] = [
  {
    type: 'trigger',
    input: '通知请求（POST /v1/notify 的 body：route_id/payload/variables/targets/priority）',
    output: '无（起点）',
    fields: [],
    ref: '消息全局变量：payload.<字段> / variables.<key> / params.<字段> / target（目标列表）',
  },
  {
    type: 'condition',
    input: '判断表达式（引用消息变量）',
    output: '{result: true/false}，按结果走 true/false 线',
    outJson: '{ "result": true }',
    fields: [{ path: 'result', desc: '判断结果 true/false' }],
    ref: '下游用 nodes.<本节点id>.result',
  },
  {
    type: 'switch',
    input: '分支依据表达式',
    output: '{value: 匹配到的值}，按值走对应分支线',
    outJson: '{ "value": "high" }',
    fields: [{ path: 'value', desc: '求值结果（匹配分支线的标签）' }],
    ref: '下游用 nodes.<本节点id>.value',
  },
  {
    type: 'loop',
    input: '遍历的列表表达式',
    output: '{iteration: 共循环次数}；每次迭代里 body 节点可用 item（当前项）/index（序号）',
    outJson: '{ "iteration": 3 }',
    fields: [{ path: 'iteration', desc: '共循环次数' }],
    ref: '循环体内用 item / index；loop 输出用 nodes.<本节点id>.iteration',
  },
  {
    type: 'transform',
    input: '计算表达式',
    output: '计算结果本身（output 即结果，不包装）',
    outJson: '结果原样，如 "P1 [告警]"',
    fields: [],
    ref: '下游直接用 nodes.<本节点id>（没有字段层）',
  },
  {
    type: 'template',
    input: '文本模板',
    output: '{text: 渲染结果}',
    outJson: '{ "text": "告警：磁盘满" }',
    fields: [{ path: 'text', desc: '渲染出的文本' }],
    ref: '下游用 nodes.<本节点id>.text；模板里写 {{ .nodes.<本节点id>.text }}',
  },
  {
    type: 'script',
    input: 'JS 函数体（只读绑定 payload/variables/params/priority/target/item/index/nodes）',
    output: 'return 值本身（JSON 可序列化：对象/数组/标量）；未 return 或返回 undefined/null → {}',
    outJson: '{ "total": 3 }',
    fields: [{ path: '<字段>', desc: 'return 对象里的字段（由脚本决定）' }],
    ref: 'return 对象时用 nodes.<本节点id>.<字段>；return 标量则整体是 nodes.<本节点id>',
  },
  {
    type: 'delay',
    input: '等待时长',
    output: '{duration, wake_at_ms}（一般不用引用）',
    outJson: '{ "duration": "5m", "wake_at_ms": 1730000000000 }',
    fields: [
      { path: 'duration', desc: '等待时长' },
      { path: 'wake_at_ms', desc: '唤醒时刻（毫秒时间戳）' },
    ],
    ref: '一般不用引用',
  },
  {
    type: 'send',
    input: '渠道/接收方/是否等待',
    output: '{delivery_id, external_id}（对端业务 ID，可能为空）',
    outJson: '{ "delivery_id": "dlv-…", "external_id": "…" }',
    fields: [
      { path: 'delivery_id', desc: '投递 ID' },
      { path: 'external_id', desc: '对端业务 ID，可能为空' },
    ],
    ref: '下游用 nodes.<本节点id>.external_id 等',
  },
  {
    type: 'fanout',
    input: '无',
    output: '无新输出（只是分叉，透传上游：单前驱原样透传、多前驱按前驱 id 归并）',
    fields: [],
    ref: '按上游节点各自的输出引用',
  },
  {
    type: 'merge',
    input: '多条分支',
    output: '各上游输出的合并',
    outJson: '{ "<前驱id>": { …该前驱输出 } }',
    fields: [{ path: '<前驱id>', desc: '该前驱的输出' }],
    ref: '下游用 nodes.<本节点id>.<前驱id>',
  },
  {
    type: 'error-handler',
    input: '上游失败信息',
    output: '{error: 错误文本, failed_node: 失败节点id}',
    outJson: '{ "error": "…", "failed_node": "s1" }',
    fields: [
      { path: 'error', desc: '错误文本' },
      { path: 'failed_node', desc: '失败节点 id' },
    ],
    ref: '下游用 nodes.<本节点id>.error / .failed_node',
  },
  {
    type: 'break',
    input: '条件表达式（可选）',
    output: '{break: 是否跳出}',
    outJson: '{ "break": true }',
    fields: [{ path: 'break', desc: '是否触发跳出' }],
    ref: '所属 loop 的输出带 {iteration: 已跑轮数, broken: true}',
  },
  {
    type: 'wait-until',
    input: '等待时刻（at 绝对时刻 / daily 每日固定 / expr 表达式，三选一）',
    output: '{waited, until}（实际等待时长与等到的时刻）',
    outJson: '{ "waited": "2h3m", "until": "2026-07-01T09:00:00+08:00" }',
    fields: [
      { path: 'waited', desc: '实际等待时长' },
      { path: 'until', desc: '等到的时刻（RFC3339）' },
    ],
    ref: '下游用 nodes.<本节点id>.until / .waited',
  },
];

export const nodeIoByType: Record<string, NodeIo> = Object.fromEntries(NODE_IO.map((io) => [io.type, io]));

// ---------------------------------------------------------------------------
// 三步上手
// ---------------------------------------------------------------------------

export const QUICKSTART_STEPS: string[] = [
  '从节点面板添加节点，拖动摆位；',
  '从节点边缘拉线连接——条件/循环节点连完线要选线的含义（true/false、body/done）；',
  '在右侧填写参数 → 保存 → 干跑预览（绿=会执行/灰=会跳过）→ 发通知实测。',
];

// ---------------------------------------------------------------------------
// 连线含义速查
// ---------------------------------------------------------------------------

export type EdgeCheatsheetItem = {
  tone: 'error' | 'body' | 'done' | 'tf' | 'plain';
  text: string;
};

export const EDGE_CHEATSHEET: EdgeCheatsheetItem[] = [
  { tone: 'error', text: '红虚线 error=失败时走这里（连到"错误处理"）' },
  { tone: 'body', text: '蓝虚线 body=循环体' },
  { tone: 'done', text: '绿实线 done=循环结束' },
  { tone: 'tf', text: 'true/false=条件判断结果' },
  { tone: 'plain', text: '无标签=直接继续' },
];

// ---------------------------------------------------------------------------
// 空画布引导
// ---------------------------------------------------------------------------

export const EMPTY_GUIDE_STEPS = '① 从节点面板添加 ② 拉线连接 ③ 配置参数后保存或干跑';
export const TEMPLATE_BUTTON_LABEL = '填充升级链示例';
export const TEMPLATE_BUTTON_TITLE = 'condition → send(await) → error-handler → send 备用';
export const GUIDE_REOPEN_TITLE = '重新打开引导';
export const GUIDE_DISMISS_KEY = 'wf.guide.dismissed';

// ---------------------------------------------------------------------------
// 数据探针（运行输入样例）与干跑结果
// ---------------------------------------------------------------------------

export const RUN_INPUT_HINT = '工作流的输入 = POST /v1/notify 的 body（payload/variables/targets/priority）';
export const SAMPLE_BUTTON_LABEL = '从最近消息取样';
export const SAMPLE_SECTION_TITLE = '示例数据（干跑输入）';
export const DRY_SAMPLE_HINT = '干跑默认携带下方样例的 payload/variables/targets/priority（在这里编辑）';

/** 干跑/运行结果表的状态中文（raw 状态：succeeded/skipped/failed/…）。 */
export const STATUS_LABELS: Record<string, string> = {
  succeeded: '执行',
  skipped: '跳过',
  failed: '出错',
  waiting: '等待',
  running: '执行中',
  pending: '未执行',
};

export function statusLabel(status: string): string {
  return STATUS_LABELS[(status || '').toLowerCase()] ?? (status || '未执行');
}

// ---------------------------------------------------------------------------
// 参数字段（中文标签 + 灰色说明 + placeholder 示例）
// ---------------------------------------------------------------------------

export type FieldDoc = {
  /** 中文标签。 */
  label: string;
  /** 灰色说明（照抄内容字典）。 */
  desc: string;
  /** placeholder 示例。 */
  placeholder?: string;
  /** 表达式类字段：下方显示可折叠「可用变量」小字 + 「可引用的上游输出」提示。 */
  expr?: boolean;
};

export const FIELD_DOCS: Record<string, FieldDoc> = {
  'condition.expr': {
    label: '判断条件',
    desc: '为 true 时走 true 线。示例：payload.severity == \'P1\'',
    placeholder: "payload.severity == 'P1'",
    expr: true,
  },
  'switch.expr': {
    label: '分支依据',
    desc: '求值后与各分支线的标签匹配。示例：payload.level',
    placeholder: 'payload.level',
    expr: true,
  },
  'loop.over': {
    label: '遍历的列表',
    desc: '要逐项处理的列表表达式（与「按次数」二选一）。示例：payload.recipients',
    placeholder: 'payload.recipients',
    expr: true,
  },
  'loop.count': {
    label: '重复次数',
    desc: '按次数循环（与「遍历列表」二选一）：数字或表达式，item=0..N-1。示例：5 或 payload.retry_times',
    placeholder: '5 或 payload.retry_times',
    expr: true,
  },
  'break.expr': {
    label: '跳出条件',
    desc: '成立才跳出循环；留空 = 执行到就跳出。示例：nodes.send.output != nil（上一步成功即收工）',
    placeholder: 'nodes.send.output != nil',
    expr: true,
  },
  'loop.as': {
    label: '每项变量名',
    desc: '循环体里用这个名字引用当前项，默认 item',
    placeholder: 'item',
  },
  'loop.maxIterations': {
    label: '最大次数',
    desc: '保险丝，超过即报错（防死循环）',
  },
  'transform.expr': {
    label: '计算表达式',
    desc: '示例：payload.title + \' [\' + payload.severity + \']\'',
    placeholder: "payload.title + ' [' + payload.severity + ']'",
    expr: true,
  },
  'transform.output': {
    label: '输出名',
    desc: '给输出起个名字备忘；下游用 nodes.<本节点id> 直接读取计算结果',
    placeholder: 'text',
  },
  'template.template': {
    label: '文本模板',
    desc: '可引用变量。示例：告警：{{ .payload.title }}',
    placeholder: '告警：{{ .payload.title }}',
    expr: true,
  },
  'script.source': {
    label: '脚本内容',
    desc: 'JS 函数体（可 const/let/return），return 值即节点输出（JSON 可序列化）。示例：const n = payload.items.length; return { total: n };',
    placeholder: 'const n = payload.items.length; return { total: n };',
    expr: true,
  },
  'script.timeout_ms': {
    label: '执行超时',
    desc: '单次执行超时（毫秒）：0=取缺省 2000，合法区间 0..30000（超过 30000 保存校验拒绝）',
    placeholder: '2000',
  },
  'wait-until.at': {
    label: '绝对时刻',
    desc: '等到这个时刻再继续（与「每日固定」/「表达式」三选一）：2026-12-01 09:00:00 格式（或 RFC3339），无时区时配合 timezone 解释。示例：2026-12-01 09:00:00',
    placeholder: '2026-12-01 09:00:00',
  },
  'wait-until.daily': {
    label: '每日固定时刻',
    desc: 'HH:MM（与「绝对时刻」/「表达式」三选一）：每天到这个时刻继续。示例：09:00',
    placeholder: '09:00',
  },
  'wait-until.expr': {
    label: '时刻表达式',
    desc: '求值为等待时刻（与「绝对时刻」/「每日固定」三选一）：字符串 = 2026-12-01 09:00:00 或 RFC3339 格式，数字 = unix 秒。示例：payload.deadline',
    placeholder: 'payload.deadline',
    expr: true,
  },
  'delay.duration': {
    label: '等待时长',
    desc: '如 30s、5m、2h',
    placeholder: '5m',
  },
  'send.channel': {
    label: '发送渠道',
    desc: '用哪个渠道发出（在「渠道」页配置）',
  },
  'send.target': {
    label: '接收方',
    desc: '手机号/邮箱/群 ID 等，留空则用消息自带目标',
    placeholder: '手机号/邮箱/群 ID',
  },
  'send.await': {
    label: '等待发送结果',
    desc: '勾选后下一步取决于发送成败（失败走 error 线，适合主备切换）；不勾选发送即视为完成',
  },
  'merge.k': {
    label: '定数 k',
    desc: '0 或留空 = 等全部分支完成后继续；k > 0 = 定数（quorum）：成功分支 ≥ k 即提前成功（输出 {succeeded, failed, k, total}），全部终态仍不足 k 则失败',
    placeholder: '0',
  },
  'limits.maxLoopIterations': {
    label: '循环次数上限',
    desc: '整个工作流允许的循环总次数（0 = 取缺省 100）',
  },
  'limits.maxParallel': {
    label: '并行上限',
    desc: '同时并行执行的分支数上限（0 = 不限，缺省 16）',
  },
  'limits.deadline': {
    label: '整体超时',
    desc: '如 10m，超过即失败',
    placeholder: '10m',
  },
};

/** 该节点类型是否有表达式类字段（expr/over/template）——决定上游提示挂在哪里。 */
export function hasExprField(nodeType: string): boolean {
  return Object.entries(FIELD_DOCS).some(([k, d]) => d.expr === true && k.startsWith(`${nodeType}.`));
}

/** 表达式类字段下方可折叠小字（默认展开）。 */
export const EXPR_HELP =
  '可用变量：payload（消息内容）、variables（消息变量）、params（payload+声明的默认值）、priority（消息优先级）、target（消息目标列表）、' +
  'item（循环当前项）、index（循环序号）、nodes.<节点id>.<字段>（上游节点输出；等价写法 nodes.<节点id>.output.<字段>；transform 直接是 nodes.<节点id>）';

/** 表达式模板类字段补充小字（template 字段用 Go 模板语法）。 */
export const EXPR_HELP_TPL = '模板语法：{{ .payload.title }}、{{ .nodes.<节点id>.text }}（变量前加点号）';

/** 找不到上游时的「消息全局变量」帮助行（逐行列出）。 */
export const GLOBAL_VAR_REFS: { path: string; desc: string }[] = [
  { path: 'payload.<字段>', desc: '消息内容' },
  { path: 'variables.<key>', desc: '消息变量' },
  { path: 'params.<字段>', desc: 'payload + 声明的默认参数' },
  { path: 'priority', desc: '消息优先级（low/normal/high/urgent）' },
  { path: 'target', desc: '消息目标列表 [{kind,id}]' },
];

// ---------------------------------------------------------------------------
// 边标签选项说明（按源节点类型给）
// ---------------------------------------------------------------------------

/** 每个边标签选项的一句话说明（true=「判断成立时走这条线」等）。 */
export function edgeOptionDoc(when: string, sourceType: string): string {
  switch (when) {
    case 'true':
      return '判断成立时走这条线';
    case 'false':
      return '判断不成立时走这条线';
    case 'error':
      return '失败时走这里，目标必须是错误处理节点';
    case 'body':
      return '循环体——逐项执行的节点链';
    case 'done':
      return '循环全部结束后走这条线';
    case 'default':
      return '求值结果与各分支标签都不匹配时走这条线';
    case '':
      return '直接继续';
    default:
      return sourceType === 'switch'
        ? `求值结果等于「${when}」时走这条线`
        : `标签「${when}」的分支线`;
  }
}
