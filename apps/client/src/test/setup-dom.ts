// Registers the jest-dom matchers for the component suites.
//
// Loaded through `setupFiles`, so it runs for every test file including the
// node-environment ones. That is deliberate and cheap: importing the matchers
// only extends `expect`, and none of them touch `document` until a DOM test
// actually calls them. Node-environment suites are unaffected.
import "@testing-library/jest-dom/vitest"
