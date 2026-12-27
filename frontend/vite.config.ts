import path from "path"
import react from "@vitejs/plugin-react"
import tailwindcss from "@tailwindcss/vite"
import { defineConfig } from "vitest/config"

export default defineConfig({
    plugins: [react(), tailwindcss()],
    resolve: {
        alias: {
            "@": path.resolve(__dirname, "./src"),
        },
    },
    server: {
        proxy: {
            // Forward /auth, /payment, etc. to backend
            '/auth': 'http://localhost:8080',
            '/payment': 'http://localhost:8080',
            '/routes': 'http://localhost:8080',
            '/admin': 'http://localhost:8080',
            '/booking': 'http://localhost:8080',
        }
    },
    build: {
        chunkSizeWarningLimit: 1000,
    },
    test: {
        environment: "happy-dom",
        setupFiles: ["./src/test/setup.ts"],
        include: ["src/**/*.{test,spec}.{ts,tsx}"],
        passWithNoTests: false,
    },
})
