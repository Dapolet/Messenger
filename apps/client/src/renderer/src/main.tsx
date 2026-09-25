import { createRoot } from "react-dom/client"
import "./style.css"
import { App } from "./App"
import { registerServiceWorker } from "./push"

const root = document.querySelector<HTMLDivElement>("#app")
if (!root) throw new Error("#app root missing")

void registerServiceWorker()

createRoot(root).render(<App />)