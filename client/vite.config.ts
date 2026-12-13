import { defineConfig } from "vite";

export default defineConfig({
    base: "/app/",
    build: {
        target: "es2022",
        sourcemap: false,
    },
});
