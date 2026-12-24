import { useCallback, useEffect, useRef } from "react"

const minReturnGap = 30 * 1000

// Runs poll at once, then again `interval` ms after each run ends, so runs never
// overlap. Pauses while the tab is hidden and catches up when the user returns.
// A new poll function runs at once, so pass a stable one. With lastPolledAt (also
// stable), its first run waits until `interval` after that time. The returned
// function polls now; called during a run, it queues one more.
export default function usePolling(poll: () => Promise<void>, interval: number, lastPolledAt?: () => number): () => void {

    const runRef = useRef<() => void>(() => {})

    useEffect(() => {

        let stopped = false
        let running = false
        let queued = false
        let lastRun = lastPolledAt?.() ?? 0
        let timer: ReturnType<typeof setTimeout> | undefined

        const run = async () => {

            if (running) {
                queued = true
                return
            }

            clearTimeout(timer)
            running = true
            lastRun = Date.now()

            try {
                await poll()
            } finally {
                running = false

                if (!stopped && queued) {
                    queued = false
                    run()
                } else if (!stopped && document.visibilityState === "visible") {
                    timer = setTimeout(run, interval)
                }
            }
        }

        const onReturn = () => {

            if (running || document.visibilityState !== "visible") return

            clearTimeout(timer)

            const sinceLastRun = Date.now() - lastRun

            if (sinceLastRun >= minReturnGap) run()
            else timer = setTimeout(run, interval - sinceLastRun)
        }

        const onVisibilityChange = () => {

            if (document.visibilityState === "visible") onReturn()
            else clearTimeout(timer)
        }

        runRef.current = run

        const wait = lastRun + interval - Date.now()

        if (wait <= 0) run()
        else if (document.visibilityState === "visible") timer = setTimeout(run, wait)

        document.addEventListener("visibilitychange", onVisibilityChange)
        window.addEventListener("focus", onReturn)

        return () => {
            stopped = true
            clearTimeout(timer)
            document.removeEventListener("visibilitychange", onVisibilityChange)
            window.removeEventListener("focus", onReturn)
        }
    }, [poll, interval, lastPolledAt])

    return useCallback(() => runRef.current(), [])
}
