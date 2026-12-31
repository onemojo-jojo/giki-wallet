/// <reference types="vite/client" />

interface ImportMetaEnv {
    readonly VITE_API_URL?: string;
    readonly VITE_TURNSTILE_SITE_KEY?: string;
    readonly VITE_GIT_SHA?: string;
}

interface ImportMeta {
    readonly env: ImportMetaEnv;
}

declare module "*.svg" {
    const content: string;
    export default content;
}