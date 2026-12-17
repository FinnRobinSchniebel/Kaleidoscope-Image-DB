import { useEffect, useState } from "react"
import { protectedAPI } from "@/components/api/jwt_apis/protected-api-client"
import getNotificationCounts_api, { NotificationCounts } from "@/components/api/getNotificationCounts-api"

const pollInterval = 5 * 60 * 1000
const minRefetchGap = 30 * 1000

// Polls only while the tab is visible, and refetches when the user returns to it.
// A failed fetch keeps the last counts.
export default function useNotificationCounts(protectedApi: protectedAPI): NotificationCounts | null {

    const [counts, setCounts] = useState<NotificationCounts | null>(null)

    useEffect(() => {

        let cancelled = false
        let latestRequest = 0
        let lastFetch = 0
        let timer: ReturnType<typeof setInterval> | undefined

        const refresh = () => {

            const request = ++latestRequest
            lastFetch = Date.now()

            getNotificationCounts_api(protectedApi).then(result => {
                if (!cancelled && result && request === latestRequest) setCounts(result)
            })
        }

        const refreshIfStale = () => {

            if (Date.now() - lastFetch >= minRefetchGap) refresh()
        }

        const startPolling = () => {

            if (timer === undefined) timer = setInterval(refresh, pollInterval)
        }

        const stopPolling = () => {

            clearInterval(timer)
            timer = undefined
        }

        const onVisibilityChange = () => {

            if (document.visibilityState === "visible") {
                refreshIfStale()
                startPolling()
            } else {
                stopPolling()
            }
        }

        refresh()

        if (document.visibilityState === "visible") startPolling()

        document.addEventListener("visibilitychange", onVisibilityChange)
        window.addEventListener("focus", refreshIfStale)

        return () => {
            cancelled = true
            stopPolling()
            document.removeEventListener("visibilitychange", onVisibilityChange)
            window.removeEventListener("focus", refreshIfStale)
        }
    }, [protectedApi])

    return counts
}
