import { useEffect, useRef, useState } from "react"

// "undocking": the dock is shrinking back to the panel's visible strip
export type DockMode = "panel" | "docked" | "undocking"

export const DOCK_MS = 300

// Swaps the live panel for a compact dock below the filter bar once the last live
// card scrolls above the dock's top edge. Only the dock's height is set here.
export function useLiveDock() {

    const [mode, setMode] = useState<DockMode>("panel")
    const panelRef = useRef<HTMLElement>(null)
    const itemsRef = useRef<HTMLDivElement>(null)
    const anchorRef = useRef<HTMLDivElement>(null)
    const dockRef = useRef<HTMLButtonElement>(null)
    const contentRef = useRef<HTMLSpanElement>(null)

    useEffect(() => {

        const panel = panelRef.current
        const items = itemsRef.current
        const anchor = anchorRef.current
        const dock = dockRef.current
        const content = contentRef.current
        const list = panel?.parentElement

        if (!panel || !items || !anchor || !dock || !content || !list) return

        let docked = false
        let handoff: number | undefined

        // the sticky anchor sits just below the filter bar whenever docking matters
        const update = () => {

            const anchorTop = anchor.getBoundingClientRect().top
            const shouldDock = items.getBoundingClientRect().bottom < anchorTop

            if (shouldDock === docked) return

            docked = shouldDock
            const strip = `${Math.max(0, panel.getBoundingClientRect().bottom - anchorTop)}px`
            clearTimeout(handoff)

            if (shouldDock) {
                dock.style.transitionProperty = "none"
                dock.style.height = strip
                void dock.offsetHeight // reflow, so the growth starts from the strip
                dock.style.transitionProperty = ""
                dock.style.height = `${content.offsetHeight}px`
                setMode("docked")
                return
            }

            dock.style.height = strip
            setMode("undocking")
            handoff = window.setTimeout(() => setMode("panel"), DOCK_MS)
        }

        const observer = new ResizeObserver(() => {

            if (docked) dock.style.height = `${content.offsetHeight}px`
        })

        observer.observe(content)

        // the panel's bottom edge can move without a scroll event
        const listObserver = new ResizeObserver(update)

        listObserver.observe(list)

        window.addEventListener("scroll", update, { passive: true })
        window.addEventListener("resize", update)

        return () => {

            window.removeEventListener("scroll", update)
            window.removeEventListener("resize", update)
            observer.disconnect()
            listObserver.disconnect()
            clearTimeout(handoff)
        }
    }, [])

    return { mode, panelRef, itemsRef, anchorRef, dockRef, contentRef }
}
