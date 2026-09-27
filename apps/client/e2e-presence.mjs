import { create, fromBinary, toBinary } from "@bufbuild/protobuf"
import {
  ClientEnvelopeSchema,
  PresenceSubscribeSchema,
  ServerEnvelopeSchema,
} from "@bloom/shared"
import { readFileSync } from "node:fs"

const { A, B } = JSON.parse(readFileSync("/tmp/presence-state.json", "utf8"))
const wsImpl = globalThis.WebSocket

function envBytes(msg) {
  return toBinary(ClientEnvelopeSchema, create(ClientEnvelopeSchema, { msg }))
}
function dec(bytes) {
  return fromBinary(ServerEnvelopeSchema, new Uint8Array(bytes))
}

function connect(token, tag) {
  const s = new wsImpl(`ws://localhost:8081/v1/ws?token=${encodeURIComponent(token)}`)
  s.binaryType = "arraybuffer"
  const inbox = []
  s.addEventListener("message", (ev) => {
    inbox.push(dec(new Uint8Array(ev.data)))
  })
  return { s, inbox }
}

const wait = (ms) => new Promise((r) => setTimeout(r, ms))
function fail(msg) {
  console.error(msg)
  process.exit(1)
}
const offline = (e, uid) =>
  e.msg.case === "presenceChanged" && e.msg.value.userId === uid && e.msg.value.presence.online === false

async function main() {
  const a = connect(A.access_token, "A")
  const b = connect(B.access_token, "B")
  await wait(1500)
  if (!a.inbox.some((e) => e.msg.case === "hello")) fail("A: no hello")
  if (!b.inbox.some((e) => e.msg.case === "hello")) fail("B: no hello")
  console.log("A + B hellos ok")

  b.s.send(envBytes({ case: "presenceSubscribe", value: create(PresenceSubscribeSchema, { userIds: [A.user.id] }) }))
  await wait(1000)

  a.s.close()
  await wait(2000)
  const o1 = b.inbox.filter((e) => offline(e, A.user.id))
  console.log(`B: offline events for A so far: ${o1.length}`)
  if (o1.length === 0) fail("B: no offline event (step 1)")
  const first = o1[o1.length - 1]
  if (first.msg.value.presence.lastSeenAt <= 0n) fail("B: lastSeenAt should be visible (privacy everyone)")
  console.log(`B: A offline lastSeenAt=${first.msg.value.presence.lastSeenAt} (visible, ok)`)

  const patch = await fetch("http://localhost:8081/v1/me", {
    method: "PATCH",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${A.access_token}` },
    body: JSON.stringify({ privacy: { last_seen: "nobody" } }),
  })
  if (!patch.ok) fail(`A: patch failed ${patch.status}`)
  console.log("A: privacy last_seen set to nobody")

  const a2 = connect(A.access_token, "A2")
  await wait(2000)
  a2.s.close()
  await wait(2000)
  const o2 = b.inbox.filter((e) => offline(e, A.user.id))
  console.log(`B: offline events for A total: ${o2.length}`)
  if (o2.length < 2) fail("B: missing masked offline event (step 2)")
  const second = o2[o2.length - 1]
  if (second.msg.value.presence.lastSeenAt !== 0n) fail(`B: lastSeenAt not masked, got ${second.msg.value.presence.lastSeenAt}`)
  console.log("B: A offline (privacy nobody) -> lastSeenAt masked to 0, ok")

  console.log("PRESENCE PROBE OK")
  process.exit(0)
}

main().catch((err) => {
  console.error("PROBE FAILED:", err.stack)
  process.exit(1)
})