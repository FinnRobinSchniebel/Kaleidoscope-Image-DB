import { useCallback, useState } from "react"
import { useProtected } from "@/components/api/jwt_apis/ProtectedProvider"
import getNotificationCounts_api, { NotificationCounts } from "@/components/api/notifications/getNotificationCounts-api"
import usePolling from "../usePolling"

const defaultInterval = 5 * 60 * 1000

// counts is null until the first answer. A failed fetch keeps the last counts.
export default function useNotificationCounts(interval = defaultInterval) {

    const protectedApi = useProtected()
    const [counts, setCounts] = useState<NotificationCounts | null>(null)

    const fetchCounts = useCallback(async () => {

        const latest = await getNotificationCounts_api(protectedApi)

        if (!latest) return

        // keeping the same object when nothing changed skips the render
        setCounts(current => JSON.stringify(current) === JSON.stringify(latest) ? current : latest)
    }, [protectedApi])

    const refreshCounts = usePolling(fetchCounts, interval)

    return { counts, refreshCounts }
}
