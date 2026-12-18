import { useEffect, useRef, useState } from "react"

// "undocking": the dock is shrinking back to the panel's visible strip
export type DockMode = "panel" | "docked" | "undocking"

export const DOCK_MS = 300

// Swaps the live panel for a compact dock on the nav once the first live card
// scrolls below the nav's top edge. Only the dock's height is set here.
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

        // the sticky anchor sits on the nav's top edge whenever docking matters
        const update = () => {

            const anchorTop = anchor.getBoundingClientRect().top
            const shouldDock = items.getBoundingClientRect().top > anchorTop

            if (shouldDock === docked) return

            docked = shouldDock
            const strip = `${Math.max(0, anchorTop - panel.getBoundingClientRect().top)}px`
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

        // cards opening or closing move the panel without a scroll event
        const listObserver = new ResizeObserver(update)

        listObserver.observe(list)

        // no direct check on mount: the page's own scroll to the bottom fires the first one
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
