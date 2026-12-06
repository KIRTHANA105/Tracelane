import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  // Self-contained server for a small Docker image (node:22-alpine).
  output: "standalone",
  cacheComponents: true,
  partialPrefetching: true,
  turbopack: {
    rules: {
      "*.css": {
        loaders: ["@tailwindcss/turbopack"],
        as: "*.css",
      },
    },
  },
};

export default nextConfig;
