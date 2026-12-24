// kshell 写的，每次启动都会重写。只有 kshell 启动的 omp 会加载它：向 kshell 报告忙闲和
// 正开着的对话，领群发的消息送进对话，做完后交回最后的回复。见 agentlink.go、batch.go。

const base = process.env.KSHELL_LINK
const headers = { Authorization: `Bearer ${process.env.KSHELL_TOKEN}`, "Content-Type": "application/json", "X-Kshell-Omp": process.env.KSHELL_OMP ?? "" }

const sleep = (ms: number) => new Promise((ok) => setTimeout(ok, ms))

export default function (pi: any) {
  if (!base) return
  let ctx: any = null
  let started = false
  let closed = false
  let item = 0 // 正在做的群发消息
  let handled = 0
  let began = false // omp 已经开始处理它
  let last: any = null
  let round = 0
  let posts: Promise<unknown> = Promise.resolve()

  async function send(body: object): Promise<boolean> {
    for (let i = 0; i < 6; i++) {
      try {
        const r = await fetch(`${base}/state`, {
          method: "POST", headers, signal: AbortSignal.timeout(10000),
          body: JSON.stringify({ ...body, session: ctx?.sessionManager?.getSessionId?.() }),
        })
        if (r.ok) return ((await r.json()) as any).ok
        if (r.status < 500) return false
      } catch {}
      await sleep(500 * 2 ** i)
    }
    return false
  }
  // 一条接一条发，免得忙闲颠倒
  const report = (body: object): Promise<boolean> => {
    const p = posts.then(() => send(body))
    posts = p
    return p
  }

  const resting = () => ctx.isIdle() && !ctx.hasPendingMessages() && !ctx.getAsyncJobSnapshot()?.running?.length

  async function poll() {
    while (!closed) {
      if (item) {
        await watchStop(item)
        continue
      }
      if (!resting()) {
        await sleep(300)
        continue
      }
      try {
        const r = await fetch(`${base}/next`, { headers, signal: AbortSignal.timeout(40000) })
        if (r.status === 200) {
          const m = (await r.json()) as any
          if (m.id === handled) await sleep(1000)
          else await take(m)
        } else if (r.status !== 204) await sleep(5000)
      } catch {
        await sleep(3000)
      }
    }
  }

  // 做着一条消息时等停止通知；做完了 kshell 会马上放它回来
  async function watchStop(id: number) {
    try {
      const r = await fetch(`${base}/next?item=${id}`, { headers, signal: AbortSignal.timeout(40000) })
      if (r.status === 200 && item === id && ((await r.json()) as any).stop) ctx.abort()
      if (r.status < 400) return sleep(300)
    } catch {}
    await sleep(3000)
  }

  async function take(m: any) {
    handled = m.id
    // 领的时候可能刚好被取消了
    if (!(await report({ busy: true, item: m.id, state: "working" }))) {
      report({ busy: !resting() })
      return
    }
    item = m.id
    began = false
    pi.sendUserMessage(m.text, ctx.isIdle() ? undefined : { deliverAs: "followUp" })
    // 用户的扩展可能把这句话拦下，一直不开始就别占着
    for (let i = 0; i < 100 && item === m.id && !began; i++) await sleep(300)
    if (item === m.id && !began && resting()) {
      item = 0
      report({ busy: false, item: m.id, state: "failed", reply: "omp 没有开始处理这条消息" })
    }
  }

  // 一轮结束后 omp 可能自己接着来（重试、后台任务、排着的消息），歇稳了才算完。
  async function settle(mine: number) {
    const need = last?.stopReason === "error" ? 20 : 3
    for (let calm = 0; calm < need; calm++) {
      await sleep(400)
      if (closed || mine !== round) return
      if (!resting()) calm = -1
    }
    if (!item || !began) {
      report({ busy: false })
      return
    }
    const id = item
    item = 0
    const text = (last?.content ?? []).filter((x: any) => x.type === "text").map((x: any) => x.text).join("\n")
    const stop = last?.stopReason
    if (stop === "aborted") report({ busy: false, item: id, state: "failed", reply: `被打断了。${text}` })
    else if (stop === "error") report({ busy: false, item: id, state: "failed", reply: `模型出错：${last.errorMessage ?? ""}\n${text}` })
    else report({ busy: false, item: id, state: "done", reply: text })
  }

  const on = (name: string, fn: (event: any) => void) => pi.on(name, (event: any, c: any) => {
    if (c.agent?.kind === "sub") return
    ctx = c
    fn(event)
  })
  on("session_start", () => {
    if (started) return
    started = true
    report({ busy: false })
    void poll()
  })
  // /new、/resume 会换对话
  on("session_switch", () => { report({ busy: !resting() }) })
  on("before_agent_start", () => { if (item) began = true })
  on("agent_start", () => {
    round++
    report({ busy: true })
  })
  // 停下来等用户：提问，或者工具要批准
  const asking = (reply: string) => { if (item && began) report({ busy: true, item, state: "asking", reply }) }
  const answered = () => { if (item && began) report({ busy: true, item, state: "working" }) }
  on("tool_execution_start", (event) => {
    if (event.toolName !== "ask") return
    // 问题是一段 HTML 表单，只留文字
    const entities: Record<string, string> = { lt: "<", gt: ">", quot: '"', "#39": "'", nbsp: " ", amp: "&" }
    const text = String(event.args?.html ?? "").replace(/<(style|script)[\s\S]*?<\/\1>/gi, "").replace(/<[^>]*>/g, "\n")
      .replace(/&(lt|gt|quot|#39|nbsp|amp);/g, (_, x) => entities[x])
    asking(text.split("\n").map((l) => l.trim()).filter(Boolean).join("\n"))
  })
  on("tool_execution_end", (event) => { if (event.toolName === "ask") answered() })
  on("tool_approval_requested", (event) => asking(`要你批准才能执行：${event.toolName ?? ""}`))
  on("tool_approval_resolved", answered)
  on("agent_end", (event) => {
    last = (event.messages ?? []).filter((m: any) => m.role === "assistant").pop() ?? null
    void settle(++round)
  })
  on("session_shutdown", () => { closed = true })
}
