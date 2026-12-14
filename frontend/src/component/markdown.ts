// Markdown, such as a model's reply, rendered as HTML, which is sanitized,
// as a model's reply can have anything in it, with links which open in a new
// tab, a QR code under a link which connects a Telegram chat, so it can be
// scanned with a phone, a map under a link to a place, and the styles of what
// it renders

import { css, html, nothing, type TemplateResult } from 'lit';
import { repeat } from 'lit/directives/repeat.js';
import { unsafeHTML } from 'lit/directives/unsafe-html.js';
import { marked } from 'marked';
import DOMPurify from 'dompurify';
import { renderSVG } from 'uqr';

// connectLink is a link which connects a Telegram chat to a session, as the
// messaging:connect tool returns it, such as https://t.me/bot?start=code
const connectLink = /^https:\/\/t\.me\/[A-Za-z0-9_]{5,32}\?start=[A-Za-z0-9_-]{1,64}$/;

// geoLink is a link to a place, by its coordinates, as a geo URI (RFC 5870),
// such as geo:52.5163,13.3777, which can have an altitude, and parameters
const geoLink = /^geo:(-?\d{1,2}(?:\.\d+)?),(-?\d{1,3}(?:\.\d+)?)(?:,[-\d.]+)?(?:[;?].*)?$/i;

// mapEmbed is the start of the address of a map which OpenStreetMap embeds
const mapEmbed = 'https://www.openstreetmap.org/export/embed.html?';

// map is a map of a place, by the address of OpenStreetMap's embedded map,
// the place's name, and the address of the place on OpenStreetMap, which
// its caption links to, as the embedded map's pin can't be
interface map {
    src: string;
    name: string;
    view: string;
}

// maxMaps is the most maps a text has, so a list of places doesn't have a
// map for each, and maps are those of the text being rendered, which are
// after its text, so they don't break its sentences
const maxMaps = 3;
let maps: map[] = [];

// place returns the coordinates of a geo URI, or undefined, when it isn't
// one, or they aren't on Earth
function place(href: string): { lat: number; lon: number } | undefined {
    const match = geoLink.exec(href);
    if (!match) {
        return undefined;
    }
    const lat = Number(match[1]);
    const lon = Number(match[2]);
    if (Math.abs(lat) > 90 || Math.abs(lon) > 180) {
        return undefined;
    }
    return { lat, lon };
}

// A link which connects a chat has its QR code under it, which is made in
// the browser, as an image, so it's sanitized as one. A link to a place is
// to it on OpenStreetMap, with its map after the text, for the first few. Other
// links are rendered as they are.
marked.use({
    renderer: {
        link(token) {
            const at = place(token.href);
            if (at) {
                const view = `https://www.openstreetmap.org/?mlat=${at.lat}&mlon=${at.lon}#map=17/${at.lat}/${at.lon}`;
                const text = this.parser.parseInline(token.tokens);
                const link = `<a href="${escapeAttribute(view)}">${text}</a>`;
                if (maps.length >= maxMaps) {
                    return link;
                }
                const dlat = 0.003;
                const dlon = dlat / Math.max(Math.cos(at.lat * Math.PI / 180), 0.1);
                const bbox = [at.lon - dlon, at.lat - dlat, at.lon + dlon, at.lat + dlat].map((v) => v.toFixed(5)).join(',');
                const src = `${mapEmbed}bbox=${bbox}&layer=mapnik&marker=${at.lat},${at.lon}`;
                if (!maps.some((m) => m.src === src)) {
                    maps.push({ src, name: token.text, view });
                }
                return link;
            }
            if (!connectLink.test(token.href)) {
                return false;
            }
            const href = escapeAttribute(token.href);
            const svg = renderSVG(token.href, { border: 2 }).replace('<svg ', '<svg shape-rendering="crispEdges" ');
            const src = 'data:image/svg+xml;base64,' + btoa(svg);
            return `<a href="${href}">${this.parser.parseInline(token.tokens)}</a>`
                + `<img class="qr" src="${src}" alt="A QR code of the link, to scan with a phone" width="160" height="160">`;
        },
    },
});

// escapeAttribute returns the text, escaped as an attribute's value
function escapeAttribute(text: string): string {
    return text.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

// Links open in a new tab, without the page they're opened from
DOMPurify.addHook('afterSanitizeAttributes', (node) => {
    if (node instanceof HTMLAnchorElement) {
        node.setAttribute('target', '_blank');
        node.setAttribute('rel', 'noopener noreferrer');
    }
});

// markdown returns the Markdown as HTML, which is sanitized, and the maps
// of the places it links, after it, which are elements of their own, by
// their addresses, so they aren't loaded again when the text changes, such
// as as a reply streams. The resolve
// function, when there is one, returns the URL a link, or an image, is to,
// such as the URL of a resource's content, for its resource:// URI, or
// undefined, to keep it, so only links, and images, are resolved, rather
// than the same text in code, or prose.
export function markdown(text: string, resolve?: (href: string) => string | undefined): TemplateResult {
    maps = [];
    const rendered = marked.parse(text, {
        async: false,
        gfm: true,
        walkTokens: resolve ? (token) => {
            if ((token.type === 'link' || token.type === 'image') && token.href) {
                token.href = resolve(token.href) ?? token.href;
            }
        } : undefined,
    });
    const found = maps;
    return html`${unsafeHTML(DOMPurify.sanitize(rendered))}${found.length > 0 ? html`<div class="maps">${repeat(found, (m) => m.src, (m) => html`<figure class="map"><iframe src=${m.src} title=${`A map of ${m.name}, from OpenStreetMap`} loading="lazy" referrerpolicy="strict-origin-when-cross-origin"></iframe><figcaption><a href=${m.view} target="_blank" rel="noopener noreferrer">${m.name}</a></figcaption></figure>`)}</div>` : nothing}`;
}

// markdownStyles are the styles of the HTML which markdown returns, within
// an element with the class markdown
export const markdownStyles = css`
    .markdown {
        line-height: 1.5;
        overflow-wrap: anywhere;
    }

    .markdown > :first-child {
        margin-top: 0;
    }

    .markdown > :last-child {
        margin-bottom: 0;
    }

    .markdown p,
    .markdown ul,
    .markdown ol,
    .markdown pre,
    .markdown table,
    .markdown blockquote {
        margin: 0 0 0.75rem;
    }

    .markdown ul,
    .markdown ol {
        padding-left: 1.5rem;
    }

    .markdown h1,
    .markdown h2,
    .markdown h3,
    .markdown h4 {
        margin: 1rem 0 0.5rem;
        font-size: 1rem;
        font-weight: 600;
    }

    .markdown img.qr {
        display: block;
        width: 10rem;
        height: 10rem;
        margin: 0.5rem 0;
        background: #fff;
        image-rendering: pixelated;
    }

    .markdown .maps {
        display: flex;
        flex-wrap: wrap;
        gap: 0.5rem;
        margin: 0.75rem 0 0;
    }

    .markdown figure.map {
        flex: 1 1 16rem;
        min-width: 0;
        max-width: 24rem;
        margin: 0;
    }

    .markdown figure.map iframe {
        display: block;
        width: 100%;
        height: 12rem;
        border: 1px solid var(--cds-border-subtle-01);
    }

    .markdown figure.map figcaption {
        margin-top: 0.25rem;
        font-size: 0.875rem;
    }

    .markdown code {
        font-family: var(--cds-code-01-font-family, 'IBM Plex Mono', monospace);
        font-size: 0.8125rem;
        background: var(--cds-layer-02);
        padding: 0 0.25rem;
    }

    .markdown pre {
        padding: 0.75rem;
        overflow-x: auto;
        background: var(--cds-layer-02);
    }

    .markdown pre code {
        padding: 0;
        background: none;
    }

    .markdown blockquote {
        padding-left: 0.75rem;
        border-left: 3px solid var(--cds-border-subtle-01);
        color: var(--cds-text-secondary);
    }

    .markdown table {
        border-collapse: collapse;
    }

    .markdown th,
    .markdown td {
        padding: 0.25rem 0.5rem;
        border: 1px solid var(--cds-border-subtle-01);
        text-align: left;
    }

    .markdown a {
        color: var(--cds-link-primary);
    }
`;
