import { ItemResult, Notification } from "@/components/api/notification-types"
import { ImportStats } from "./ImportSummary"

// stand-ins until the list and live APIs are wired up

export interface LiveImport {
    id: string
    kind: "sync" | "zip"
    origin: string
    started: string
    total: number // the backend doesn't send an up-front total yet
    stats: ImportStats
}

const items = (count: number, prefix: string): ItemResult[] =>
    Array.from({ length: count }, (_, i) => ({ ref: `${prefix}-${i}` }))

// newest first, like the API
export const placeholderNotifications: Notification[] = [
    {
        id: "n9", type: "import_report", created_at: "2026-12-16T08:00:00", updated_at: "2026-12-16T08:00:00",
        payload: {
            origin: "pixiv", started: "2026-12-16T07:58:00", finished: "2026-12-16T08:00:00", outcome: "completed",
            added: items(4, "a"), updated: items(2, "u"), pending: items(1, "p"), skipped: items(3, "s"),
            missing: items(1, "m"), unchanged: 150,
        },
    },
    {
        id: "n8", type: "pending_image_update", status: "pending", created_at: "2026-12-15T20:10:00", updated_at: "2026-12-15T20:10:00",
        payload: { set_id: "s8", service: "pixiv", source_id: "987654321" },
    },
    {
        id: "n7", type: "import_report", created_at: "2026-12-15T08:00:00", updated_at: "2026-12-15T08:00:00",
        payload: {
            origin: "pixiv", started: "2026-12-15T08:00:00", finished: "2026-12-15T08:00:00", outcome: "failed",
            error: "couldn't sign in", failed: items(1, "f"), unchanged: 0,
        },
    },
    {
        id: "n6", type: "suggested_merge", status: "pending", created_at: "2026-12-14T09:31:00", updated_at: "2026-12-14T09:31:00",
        payload: { set_id: "s6", candidates: [{ set_id: "c6a" }, { set_id: "c6b" }] },
    },
    {
        id: "n5", type: "pending_image_update", status: "pending", created_at: "2026-12-13T11:15:00", updated_at: "2026-12-13T11:15:00",
        read_at: "2026-12-13T12:00:00",
        payload: { set_id: "s5", service: "pixiv", source_id: "555000111" },
    },
    {
        id: "n4", type: "import_report", created_at: "2026-12-12T14:02:00", updated_at: "2026-12-12T14:02:00",
        read_at: "2026-12-12T15:00:00",
        payload: {
            origin: "art_dump.zip", started: "2026-12-12T14:00:00", finished: "2026-12-12T14:02:00", outcome: "completed",
            added: items(31, "a"), skipped: items(2, "s"), unchanged: 0,
        },
    },
    {
        id: "n3", type: "suggested_merge", status: "invalid", created_at: "2026-12-11T17:40:00", updated_at: "2026-12-11T17:40:00",
        read_at: "2026-12-11T18:00:00",
        payload: { set_id: "s3", candidates: [{ set_id: "c3" }] },
    },
    {
        id: "n2", type: "suggested_merge", status: "combined", created_at: "2026-12-11T09:05:00", updated_at: "2026-12-11T09:05:00",
        read_at: "2026-12-11T10:00:00",
        payload: { set_id: "s2", candidates: [{ set_id: "c2" }] },
    },
    {
        id: "n1", type: "pending_image_update", status: "declined", created_at: "2026-12-10T18:20:00", updated_at: "2026-12-10T18:20:00",
        read_at: "2026-12-10T19:00:00",
        payload: { set_id: "s1", service: "pixiv", source_id: "123456789" },
    },
]

export const placeholderLiveImports: LiveImport[] = [
    {
        id: "l1", kind: "sync", origin: "pixiv", started: "2026-12-17T10:41:00", total: 120,
        stats: { added: 2, updated: 0, pending: 0, skipped: 0, failed: 0, missing: 0, unchanged: 48 },
    },
    {
        id: "l2", kind: "zip", origin: "photos_2026.zip", started: "2026-12-17T10:52:00", total: 40,
        stats: { added: 12, updated: 0, pending: 0, skipped: 1, failed: 0, missing: 0, unchanged: 0 },
    },
]
