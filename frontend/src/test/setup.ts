import "@testing-library/jest-dom/vitest"
import { beforeEach } from "vitest"
import { createWebLocks, setWebLocks } from "./webLocks"

// The test DOM has no Web Locks, unlike current browsers. Tests for older ones remove it.
beforeEach(() => setWebLocks(createWebLocks()))
