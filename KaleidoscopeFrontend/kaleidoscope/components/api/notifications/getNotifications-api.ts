import { GORequest } from "../apicaller"
import { NotificationType } from "./getNotificationCounts-api"
import { protectedAPI } from "../jwt_apis/protected-api-client"
import { NotificationPage } from "../notification-types"

const pageSize = 30

interface GetNotificationsArgs {
    type?: NotificationType // every type when left out
    cursor?: string // a page's next_cursor; the newest page when left out
}

// null on failure
export default async function getNotifications_api(protectedApi: protectedAPI, { type, cursor }: GetNotificationsArgs): Promise<NotificationPage | null> {

    const params = new URLSearchParams({ limit: String(pageSize) })

    if (type) params.set("type", type)

    if (cursor) params.set("cursor", cursor)

    const newRequest: GORequest = {
        endpoint: `/notifications?${params}`,
        type: "GET",
        header: {},
    }
    const { status, response } = await protectedApi.CallProtectedAPI(newRequest)

    if (status !== 200) return null

    return response as NotificationPage
}
