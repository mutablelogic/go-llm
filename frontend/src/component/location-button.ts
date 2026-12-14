// A button which shares where the person is, from the browser, which sets
// their location, and time zone, and which is disabled while it's found. It
// fires an event, which the location controller shares the position for.

import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import iconLoader from '@carbon/web-components/es/globals/internal/icon-loader.js';
import LocationCurrent16 from '@carbon/icons/es/location--current/16.js';

// Carbon components
import '@carbon/web-components/es/components/icon-button/index.js';

@customElement('llm-location-button')
export class LocationButton extends LitElement {
    // The name of the event fired to share where the person is, which
    // bubbles out of the chat's box, to the location controller
    static readonly eventShare = 'llm-location-share';

    // Whether where the person is is being found, and shared
    @property({ type: Boolean, reflect: true })
    locating = false;

    @property({ type: Boolean, reflect: true })
    disabled = false;

    render() {
        const label = this.locating ? 'Finding where you are…' : 'Share your location';
        return html`
            <cds-icon-button kind="secondary" size="md" align="top-left" ?disabled=${this.disabled || this.locating}
                @click=${() => this.dispatchEvent(new CustomEvent(LocationButton.eventShare, { bubbles: true, composed: true }))}>
                ${iconLoader(LocationCurrent16, { slot: 'icon' })}
                <span slot="tooltip-content">${label}</span>
            </cds-icon-button>
        `;
    }
}

declare global {
    interface HTMLElementTagNameMap {
        'llm-location-button': LocationButton;
    }
}
