// The location controller, which shares where the person is, from the
// browser, when they choose the chat box's location button. The browser asks
// them, the first time, whether the page may know where they are. The server
// keeps the coordinates rounded to about a kilometre, names the place there,
// and sets their time zone to the browser's, unless they declined to say
// them. The button isn't shown when the browser can't find where they are,
// such as on a page which isn't secure.

import { ChatView } from '../component/chat-view';
import { LocationButton } from '../component/location-button';
import { setPosition } from '../api/memory';
import type { Details } from '../schema/memory';
import type { NotificationController } from '@mutablelogic/go-server/notification';

// options are how the browser finds where the person is: roughly, which is
// quicker on a phone, and saves its battery, and precisely, at the same time,
// as some browsers only find it one way, such as Chrome on a Mac, precisely,
// from a position found in the last half an hour, when there is one, which
// is quick. The server rounds it to about a kilometre.
const options: Record<string, PositionOptions> = {
    rough: { enableHighAccuracy: false, timeout: 30_000, maximumAge: 30 * 60_000 },
    precise: { enableHighAccuracy: true, timeout: 45_000, maximumAge: 30 * 60_000 },
};

// errors are what's said when the browser can't find where the person is, by
// its error's code
const errors: Record<number, string> = {
    1: "The page isn't allowed to know where you are: allow it in the browser's settings for this page, to share your location",
    2: "The browser couldn't find where you are. Check that location services are on, and allowed for this browser, in your system's settings, such as Privacy & Security on a Mac",
    3: "The browser took too long to find where you are. Check that location services are on, and allowed for this browser, in your system's settings, such as Privacy & Security on a Mac",
};

export class LocationController {
    private readonly view: ChatView | null;
    private readonly notifications: NotificationController;

    constructor(view: ChatView | null, notifications: NotificationController) {
        this.view = view;
        this.notifications = notifications;
        if (!view || !supported()) {
            return;
        }
        view.location = true;
        view.addEventListener(LocationButton.eventShare, () => void this.share());
    }

    // share finds where the person is, and sets their location, and time
    // zone, from it, and says what they're set to, or why they weren't
    async share() {
        const view = this.view;
        if (!view || view.locating) {
            return;
        }
        // The chat it's shared in, which is the one open now, as another may
        // be opened while the browser finds where the person is
        const session = view.session?.id;
        view.locating = true;
        const started = performance.now();
        try {
            await logPermission();
            console.debug('[location] finding where you are', options);
            const position = await currentPosition();
            console.debug('[location] found in %d ms, to %d m, near %s, %s',
                Math.round(performance.now() - started), Math.round(position.coords.accuracy),
                position.coords.latitude.toFixed(2), position.coords.longitude.toFixed(2));
            const sent = performance.now();
            const details = await setPosition({
                lat: position.coords.latitude,
                lon: position.coords.longitude,
                timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
                source: 'browser',
                session,
            });
            console.debug('[location] set by the server in %d ms', Math.round(performance.now() - sent), details.location, details.timezone);
            this.shared(details);
        } catch (error) {
            const code = (error as GeolocationPositionError | undefined)?.code;
            console.warn('[location] failed after %d ms: %s, code %s', Math.round(performance.now() - started),
                (error as { message?: string } | undefined)?.message ?? String(error), code ?? 'none');
            if (typeof code === 'number' && errors[code]) {
                this.notifications.error("Your location couldn't be shared", errors[code]);
            } else {
                this.notifications.error("Your location couldn't be shared", error);
            }
        } finally {
            view.locating = false;
        }
    }

    // shared says what the person's location, and time zone, were set to, or
    // that the location wasn't, as they declined to say it
    private shared(details: Details) {
        const location = details.location;
        if (!location || location.declined) {
            this.notifications.push({
                kind: 'info',
                title: "Your location wasn't shared",
                subtitle: "You chose not to say where you are. Tell the assistant, if you'd like it to know.",
            });
            return;
        }
        const zone = details.timezone && !details.timezone.declined ? details.timezone.value : undefined;
        this.notifications.push({
            kind: 'success',
            title: 'Your location is shared',
            subtitle: zone ? `${location.value} · ${zone}` : location.value ?? '',
        });
    }
}

// supported returns whether the browser can find where the person is, which
// needs a page which is secure, such as one served over HTTPS, or locally
function supported(): boolean {
    return window.isSecureContext && 'geolocation' in navigator;
}

// logPermission logs whether the page is secure, and whether it's allowed to
// know where the person is, which the browser says it is, or asks, or not
async function logPermission() {
    let state = 'unknown';
    try {
        state = (await navigator.permissions.query({ name: 'geolocation' })).state;
    } catch {
        // The browser can't say, such as an older Safari
    }
    console.debug('[location] secure page: %s, permission: %s', window.isSecureContext, state);
}

// currentPosition returns where the browser finds the person is, by whichever
// of the ways finds it first, or the error of finding it precisely, when
// neither does
async function currentPosition(): Promise<GeolocationPosition> {
    const find = (way: string) => new Promise<GeolocationPosition>((resolve, reject) =>
        navigator.geolocation.getCurrentPosition((position) => {
            console.debug('[location] found %s', way);
            resolve(position);
        }, (error) => {
            console.debug('[location] not found %s: %s, code %d', way, error.message, error.code);
            reject(error);
        }, options[way]));
    try {
        return await Promise.any(Object.keys(options).map(find));
    } catch (error) {
        const errors = (error as AggregateError).errors ?? [];
        throw errors[errors.length - 1] ?? error;
    }
}
