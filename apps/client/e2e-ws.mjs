import { create, fromBinary, toBinary } from "@bufbuild/protobuf"
import {
  ClientEnvelopeSchema,
  ReadUpToSchema,
  SendMessageSchema,
  ServerEnvelopeSchema,
  SyncQuerySchema,
  TypingSchema,
} from "@bloom/shared"
import { randomUUID } from "node:crypto"
import { readFileSync } from "node:fs"

const { A, B, chatId } = JSON.parse(readFileSync("/tmp/e2e-state.json", "utf8"))

function envBytes(msg) {
  return toBinary(ClientEnvelopeSchema, create(ClientEnvelopeSchema, { msg }))
}
function dec(bytes) {
  return fromBinary(ServerEnvelopeSchema, new Uint8Array(bytes))
}

function connect(token, tag) {
  const ws = new WebSocket(`ws://localhost:8080/v1/ws?token=${encodeURIComponent(token)}`)
  ws.binaryType = "arraybuffer"
  const inbox = []
  ws.onmessage = (ev) => {
    const env = dec(new Uint8Array(ev.data))
    inbox.push(env)
    if (env.msg.case === "error") {
      console.log(`[${tag}] <- error code=${env.msg.value.code} msg=${JSON.stringify(env.msg.value.message)}`)
    } else {
      console.log(`[${tag}] <- ${env.msg.case}`)
    }
  }
  ws.onerror = () => console.log(`[${tag}] ws error`)
  ws.onclose = (e) => console.log(`[${tag}] ws close ${e.code}`)
  ws.onopen = () => console.log(`[${tag}] ws open`)
  return { ws, inbox, tag }
}

const wait = (ms) => new Promise((r) => setTimeout(r, ms))

const alice = connect(A.access_token, "A")
const bob = connect(B.access_token, "B")
await wait(2500)

function expectHello(client, tag) {
  const hello = client.inbox.find((e) => e.msg.case === "hello")
  if (!hello) {
    console.error(`${tag}: missing hello`); process.exit(1)
  }
  console.log(`${tag}: hello self=${hello.msg.value.self.username}`)
}
expectHello(alice, "A")
expectHello(bob, "B")

// A sends a message (exact renderer path)
alice.ws.send(
  envBytes({
    case: "sendMessage",
    value: create(SendMessageSchema, {
      conversationId: chatId,
      clientMessageId: randomUUID(),
      content: { type: { case: "text", value: { text: "hello from alice" } } },
      clientTs: BigInt(Date.now()),
    }),
  }),
)
await wait(2500)

const aAck = alice.inbox.find((e) => e.msg.case === "ack")
if (!aAck) {
  console.error("A: missing ack for own message"); process.exit(1)
}
const bGot = bob.inbox.find((e) => e.msg.case === "newMessages")
if (!bGot || bGot.msg.value.messages[0].content?.type.case !== "text") {
  console.error("B: missing newMessages echo"); process.exit(1)
}
console.log(
  `A got ack seq=${aAck.msg.value.seq} msgId=${aAck.msg.value.messageId.slice(0, 8)}`,
)
console.log(
  `B got text="${bGot.msg.value.messages[0].content?.type.value?.text}" seq=${bGot.msg.value.messages[0].seq}`,
)
const seq = bGot.msg.value.messages[0].seq

// B sends read receipt up to seq
bob.ws.send(
  envBytes({
    case: "readUpTo",
    value: create(ReadUpToSchema, { conversationId: chatId, seq }),
  }),
)
await wait(2500)
const aRead = alice.inbox.find((e) => e.msg.case === "readReceipt")
if (!aRead || aRead.msg.value.seq !== seq) {
  console.error("A: missing readReceipt"); process.exit(1)
}
console.log(`A got readReceipt user=${aRead.msg.value.userId.slice(0, 8)} seq=${aRead.msg.value.seq}`)

// A sends typing -> B sees typing envelope
alice.ws.send(
  envBytes({
    case: "typing",
    value: create(TypingSchema, {
      conversationId: chatId,
      userId: A.user.id,
      isTyping: true,
    }),
  }),
)
await wait(2500)
const bTyping = bob.inbox.find((e) => e.msg.case === "typing")
if (!bTyping || bTyping.msg.value.isTyping !== true) {
  console.error("B: missing typing event"); process.exit(1)
}
console.log("B got typing=true")

// B syncs to detect gap (cursor one behind latest)
bob.ws.send(
  envBytes({
    case: "syncQuery",
    value: create(SyncQuerySchema, { lastSeqs: { [chatId]: seq - 1n } }),
  }),
)
await wait(2500)
const bGap = bob.inbox.find((e) => e.msg.case === "syncGap")
if (!bGap || bGap.msg.value.afterSeq !== seq - 1n) {
  console.error("B: missing syncGap"); process.exit(1)
}
console.log(`B got syncGap after_seq=${bGap.msg.value.afterSeq}`)

console.log("WS E2E OK")
process.exit(0)