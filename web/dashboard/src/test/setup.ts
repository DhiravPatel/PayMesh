import '@testing-library/jest-dom/vitest';
import { cleanup } from '@testing-library/react';
import { afterEach } from 'vitest';
import { api } from '../api/client';

afterEach(() => {
  cleanup();
  window.sessionStorage.clear();
  api.reset();
});

// jsdom does not implement scrollIntoView / matchMedia; some browsers APIs are stubbed here.
if (!Element.prototype.scrollIntoView) {
  Element.prototype.scrollIntoView = () => undefined;
}
