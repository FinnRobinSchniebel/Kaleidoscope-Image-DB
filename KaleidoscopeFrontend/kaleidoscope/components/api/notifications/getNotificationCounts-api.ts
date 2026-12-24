import { GORequest } from "../apicaller"
import { protectedAPI } from "../jwt_apis/protected-api-client"

export type NotificationType = "import_report" | "suggested_merge" | "pending_image_update"

export interface NotificationCounts {
    unread: Record<NotificationType, number>
    action_needed: number
}

export function unreadTotal(counts: NotificationCounts | null): number {

    if (!counts) return 0

    return Object.values(counts.unread).reduce((sum, n) => sum + n, 0)
}

export function needsAction(counts: NotificationCounts | null): boolean {

    return (counts?.action_needed ?? 0) > 0
}

export default async function getNotificationCounts_api(protectedApi: protectedAPI): Promise<NotificationCounts | null> {

    const newRequest: GORequest = {
        endpoint: "/notifications/counts",
        type: "GET",
        header: {},
    }
    const { status, response } = await protectedApi.CallProtectedAPI(newRequest)
    if (status != 200) return null
    return response as NotificationCounts

}
