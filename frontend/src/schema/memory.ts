// The memory's schema, of its details, which are what's known of the
// person, and the assistant

// Detail is a detail's value, or that the person declined to say it
export interface Detail {
    value?: string;
    declined?: boolean;
    position?: Position;  // The location's coordinates, rounded to about a kilometre
    source?: string;      // Where it came from, such as browser, or telegram
    modified?: string;    // When it was set
}

// Position is coordinates
export interface Position {
    lat: number;
    lon: number;
}

// PositionRequest is where the person is, which sets their location, and
// time zone, unless they declined to say them
export interface PositionRequest extends Position {
    timezone?: string;  // By its IANA name, such as Europe/Berlin
    source?: string;    // Where it came from, such as browser
    session?: string;   // The chat it was shared in, which is told when it's another place
}

// Details are the details which are known, or declined
export interface Details {
    name?: Detail;
    assistant?: Detail;
    location?: Detail;
    timezone?: Detail;
    language?: Detail;
}

// detailValue returns the detail's value, when it's known, and not declined
export function detailValue(detail?: Detail): string | undefined {
    return detail && !detail.declined && detail.value ? detail.value : undefined;
}
