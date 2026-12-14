// The memory's API

import { request } from './client';
import type { Details, PositionRequest } from '../schema/memory';

// getDetails returns the memory's details, such as the names of the person,
// and the assistant
export function getDetails(signal?: AbortSignal): Promise<Details> {
    return request<Details>('GET', '/memory/detail', { signal });
}

// setPosition sets where the person is, from coordinates, which sets their
// location, named by the place there, and their time zone, unless they
// declined to say them, and returns the details
export function setPosition(position: PositionRequest, signal?: AbortSignal): Promise<Details> {
    return request<Details>('PUT', '/memory/position', { body: position, signal });
}
