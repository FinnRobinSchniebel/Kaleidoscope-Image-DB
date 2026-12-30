export const notificationTypes = ["import_report", "suggested_merge", "pending_image_update"] as const

export type NotificationType = typeof notificationTypes[number]

export type Outcome = "completed" | "failed" | "cancelled"

export type NotificationStatus = "pending" | "combined" | "accepted" | "declined" | "invalid"

export type MatchKind = "exact" | "similar"

export interface ItemResult {
    ref: string
    set_id?: string
    reason?: string
}

export interface ImportReport {
    origin: string // service name or zip file name
    started: string
    finished: string
    outcome: Outcome
    error?: string
    added?: ItemResult[]
    updated?: ItemResult[]
    pending?: ItemResult[]
    skipped?: ItemResult[]
    failed?: ItemResult[]
    missing?: ItemResult[]
    unchanged: number
    notes?: string[]
}

export interface ImportStats {
    added: number
    updated: number
    pending: number
    skipped: number
    failed: number
    missing: number
    unchanged: number
}

// note: the API sends neither id nor total
export interface LiveImport {
    id: string
    kind: "sync" | "zip"
    origin: string
    started: string
    total: number
    stats: ImportStats
}

export interface ImagePair {
    image_id: string
    candidate_image_id: string
    match: MatchKind
}

export interface MergeCandidate {
    set_id: string
    pairs?: ImagePair[]
}

export interface SuggestedMerge {
    set_id: string
    candidates: MergeCandidate[]
}

export interface PendingImageUpdate {
    set_id: string
    service: string
    source_id: string
}

interface NotificationBase {
    id: string
    user_id: string
    type: NotificationType
    created_at: string
    updated_at: string
    read_at?: string // absent until read
}

export interface ImportReportNotification extends NotificationBase {
    type: "import_report"
    payload: ImportReport
}

export interface SuggestedMergeNotification extends NotificationBase {
    type: "suggested_merge"
    status: NotificationStatus
    payload: SuggestedMerge
}

export interface PendingImageUpdateNotification extends NotificationBase {
    type: "pending_image_update"
    status: NotificationStatus
    payload: PendingImageUpdate
}

export type ActionNotification = SuggestedMergeNotification | PendingImageUpdateNotification

export type Notification = ImportReportNotification | ActionNotification

export interface NotificationPage {
    notifications: Notification[] // can be short or empty while next_cursor is set
    next_cursor?: string // absent on the last page
}
