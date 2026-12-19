/**
 * channelHealth.ts
 * Results of the server's nightly channel check (ffprobe of every live channel), used to mark
 * channels that did not play in the guide and to show the summary in the admin panel.
 */

import { apiFetch } from './api.js';
import { t } from './i18n.js';

export interface ChannelHealthEntry {
    ok: boolean;
    info?: string | null;
    error?: string | null;
    checkedAt: string;
    failCount: number;
}

export interface ChannelHealthReport {
    status: { running: boolean; paused: boolean; done: number; total: number; startedAt: string | null; finishedAt: string | null; hour: number };
    okCount: number;
    offline: { name: string; id: string; error: string | null; failCount: number }[];
    channels: Record<string, ChannelHealthEntry>;
}

let byUrl: Record<string, ChannelHealthEntry> = {};

/** Fetches the latest report; keeps the previous one when the request fails. */
export async function loadChannelHealth(): Promise<ChannelHealthReport | null> {
    try {
        const res = await apiFetch('/api/channels/health');
        if (!res || !res.ok) return null;
        const report: ChannelHealthReport = await res.json();
        byUrl = report.channels || {};
        return report;
    } catch (e) {
        console.warn('[HEALTH] Could not load channel health:', e);
        return null;
    }
}

export function channelHealthFor(url: string): ChannelHealthEntry | undefined {
    return byUrl[url];
}

const escapeAttr = (s: string) => String(s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]!));

/** Badge for a channel that failed its last check ('' when it played or was never checked). */
export function offlineBadgeHTML(url: string): string {
    const h = byUrl[url];
    if (!h || h.ok) return '';
    const when = h.checkedAt ? new Date(h.checkedAt).toLocaleString([], { dateStyle: 'short', timeStyle: 'short' }) : '';
    const title = `${t('Did not play during the channel check')} (${when})${h.error ? ` — ${h.error}` : ''}`;
    return `<span class="offline-badge" title="${escapeAttr(title)}">${escapeAttr(t('Offline'))}</span>`;
}
