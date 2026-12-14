import {WorkerEntrypoint} from 'cloudflare:workers';

const privateHeaders = {'Cache-Control': 'no-store', 'Referrer-Policy': 'no-referrer'};

export default {
    async fetch(request, env, ctx) {
        const url = new URL(request.url);
        if (url.pathname !== '/stream') return new Response(null, {status: 404, headers: privateHeaders});
        if (request.method !== 'GET' && request.method !== 'HEAD') {
            return new Response(null, {status: 405, headers: {...privateHeaders, Allow: 'GET, HEAD'}});
        }
        // Cloudflare adds CF-Worker to Worker fetch() subrequests.
        if (url.protocol !== 'https:' || request.headers.has('CF-Worker')) {
            return new Response(null, {status: 403, headers: privateHeaders});
        }
        if (!env.STREAM_IP_LIMITER || !env.STREAM_SESSION_LIMITER) {
            return new Response(null, {status: 503, headers: privateHeaders});
        }
        const ip = request.headers.get('CF-Connecting-IP') || 'unknown';
        if (!(await env.STREAM_IP_LIMITER.limit({key: ip})).success) {
            return new Response(null, {status: 429, headers: {...privateHeaders, 'Retry-After': '60'}});
        }

        const chatID = url.searchParams.get('chat_id') || '';
        const trackID = url.searchParams.get('track_id') || '';
        const session = url.searchParams.get('session') || '';
        if (!/^-?[1-9]\d{0,18}$/.test(chatID) || !trackID || trackID.length > 256 || !/^[0-9a-f]{64}$/.test(session)) {
            return new Response(null, {status: 400, headers: privateHeaders});
        }
        if (!(await env.STREAM_SESSION_LIMITER.limit({key: session})).success) {
            return new Response(null, {status: 429, headers: {...privateHeaders, 'Retry-After': '60'}});
        }
        const range = request.headers.get('Range');
        if (range !== null && !/^bytes=(?:\d{1,19}-\d{0,19}|-\d{1,19})$/.test(range)) {
            return new Response(null, {status: 400, headers: privateHeaders});
        }

        // Every viewer is checked at the origin before consulting the shared cache.
        const probe = await fetch(url, {method: 'HEAD', redirect: 'manual', cache: 'no-store'});
        if (probe.status === 302) {
            const location = probe.headers.get('Location');
            return location ? new Response(null, {status: 302, headers: {...privateHeaders, Location: location}})
                : new Response(null, {status: 502, headers: privateHeaders});
        }
        if (probe.status !== 200) {
            const headers = new Headers(privateHeaders);
            if (probe.headers.has('Retry-After')) headers.set('Retry-After', probe.headers.get('Retry-After'));
            return new Response(null, {status: probe.status, headers});
        }
        // A metadata request must never fill the audio cache with a full origin GET.
        if (request.method === 'HEAD') {
            const headers = new Headers(probe.headers);
            headers.delete('Set-Cookie');
            headers.set('Cache-Control', 'private, max-age=3600');
            headers.set('Referrer-Policy', 'no-referrer');
            return new Response(null, {status: 200, headers});
        }

        const version = probe.headers.get('X-Stream-Version');
        if (!/^[0-9a-f]{16}$/.test(version || '')) {
            return new Response(null, {status: 502, headers: privateHeaders});
        }
        const sharedURL = new URL('/stream', url);
        sharedURL.searchParams.set('chat_id', chatID);
        sharedURL.searchParams.set('track_id', trackID);
        sharedURL.searchParams.set('v', version);
        sharedURL.searchParams.set('host', url.host);
        const headers = new Headers({'X-Stream-Session': session});
        if (request.headers.has('Range')) headers.set('Range', request.headers.get('Range'));
        if (request.headers.has('If-Range')) headers.set('If-Range', request.headers.get('If-Range'));
        const media = await ctx.exports.MediaCache.fetch(new Request(sharedURL, {method: request.method, headers}));
        const viewerHeaders = new Headers(media.headers);
        viewerHeaders.set('Cache-Control', media.ok ? 'private, max-age=3600' : 'no-store');
        viewerHeaders.set('Referrer-Policy', 'no-referrer');
        if (media.headers.has('CF-Cache-Status')) viewerHeaders.set('X-Media-Cache', media.headers.get('CF-Cache-Status'));
        return new Response(media.body, {status: media.status, headers: viewerHeaders});
    }
};

// The public route targets the gateway above. This entrypoint shares audio
// by track and file version while keeping listener tokens out of its cache key.
export class MediaCache extends WorkerEntrypoint {
    async fetch(request) {
        const session = request.headers.get('X-Stream-Session');
        if (!/^[0-9a-f]{64}$/.test(session || '')) {
            return new Response(null, {status: 401, headers: privateHeaders});
        }
        const originURL = new URL(request.url);
        originURL.searchParams.set('session', session);
        // Workers Cache needs a full 200 response to store and slice byte ranges.
        const origin = await fetch(originURL, {method: 'GET', redirect: 'manual', cache: 'no-store'});
        if (origin.status !== 200) return origin;
        const cacheHeaders = new Headers(origin.headers);
        cacheHeaders.delete('Set-Cookie');
        cacheHeaders.set('Cache-Control', 'public, max-age=3600');
        return new Response(origin.body, {status: 200, headers: cacheHeaders});
    }
}
