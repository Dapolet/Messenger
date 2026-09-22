// Re-export the generated morse protobuf so TypeScript consumers (and the
// Electron renderer) resolve the whole Morse wire model from a single module
// entry — `@morse/shared` — without knowing the buf output layout.
// Regenerated/kept in sync by `pnpm gen:proto`.
export * from "./morse_pb.js"
