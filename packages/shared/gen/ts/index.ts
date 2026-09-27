// Re-export the generated bloom protobuf so TypeScript consumers (and the
// Electron renderer) resolve the whole Bloom wire model from a single module
// entry — `@bloom/shared` — without knowing the buf output layout.
// Regenerated/kept in sync by `pnpm gen:proto`.
export * from "./bloom_pb.js"
