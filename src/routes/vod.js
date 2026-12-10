// Routes: VOD library, details, categories and duration probing.
'use strict';

const express = require('express');
const { execFile } = require('child_process');
const XtreamClient = require('../../xtreamClient');
const { db, dbAll, dbGet, dbRun } = require('../db');
const { requireAuth } = require('../middleware/auth');
const { isValidHttpStreamUrl } = require('../security');
const { getSettings } = require('../settings');

const router = express.Router();

// --- NEW: VOD Library Endpoint (Reads from DB and builds URLs) ---
router.get('/api/vod/library', requireAuth, async (req, res) => {
    console.log('[API_VOD] Request received for /api/vod/library (DB Query)');
    try {
        // FETCH USER PERMISSIONS
        let allowedSources = null;
        try {
            const user = await dbGet(db, "SELECT id, isAdmin, allowed_sources FROM users WHERE id = ?", [req.session.userId]);
            if (user && !user.isAdmin && user.id !== 1 && !req.session.isAdmin && user.allowed_sources) {
                const parsed = JSON.parse(user.allowed_sources);
                if (parsed && typeof parsed === 'object' && Object.keys(parsed).length > 0) {
                    allowedSources = parsed;
                }
            }
        } catch (dbErr) {
            console.error("[API_VOD] Error fetching user permissions:", dbErr);
        }

        // 1. Get active XC providers from settings
        const settings = getSettings();
        let activeXcProviders = settings.m3uSources.filter(s => s.isActive && s.type === 'xc');

        // FILTER PROVIDERS
        if (allowedSources) {
            activeXcProviders = activeXcProviders.filter(p => {
                if (allowedSources[p.id]) {
                    // Check if specifically allowed
                    if (allowedSources[p.id].allowed) {
                        return true;
                    }
                    return false;
                }
                // If allowedSources exists but source not in it, assume blocked (whitelist approach)
                return false;
            });
            console.log(`[API_VOD] Filtered VOD providers for user ${req.session.username}. Allowed: ${activeXcProviders.map(p => p.name).join(', ')}`);
        }

        const providerMap = new Map();
        activeXcProviders.forEach(p => {
            try {
                const xcInfo = JSON.parse(p.xc_data);
                const url = new URL(xcInfo.server);
                providerMap.set(p.id, {
                    baseUrl: `${url.protocol}//${url.host}`,
                    username: xcInfo.username,
                    password: xcInfo.password,
                    selectedGroups: new Set(Array.isArray(p.selectedGroups) ? p.selectedGroups : [])
                });
            } catch (e) {
                console.error(`[API_VOD] Skipping provider ${p.name}, invalid XC data: ${e.message}`);
            }
        });
        const activeProviderIds = Array.from(providerMap.keys());
        if (activeProviderIds.length === 0) {
            console.log('[API_VOD] No active XC providers found. Returning empty library.');
            return res.json({ movies: [], series: [] });
        }

        const providerIdPlaceholders = activeProviderIds.map(() => '?').join(',');

        // 2. Fetch all movies from active providers
        const movieQuery = `
            SELECT m.provider_unique_id, m.name, m.year, m.description, m.logo, m.tmdb_id, m.imdb_id, m.category_name,
                   m.director, m.cast, m.genre, m.rating, m.duration, m.duration_secs, m.release_date, m.country, m.backdrop_url, m.youtube_trailer,
                   r.stream_id, r.container_extension, r.provider_id
            FROM movies m
            JOIN provider_movie_relations r ON m.id = r.movie_id
            WHERE r.provider_id IN (${providerIdPlaceholders})
            ORDER BY m.name
        `;
        const movies = await dbAll(db, movieQuery, activeProviderIds);

        const processedMovies = movies.map(m => {
            const provider = providerMap.get(m.provider_id);
            if (!provider) return null; // Skip if provider is not active

            // SOURCE GROUP FILTER: skip categories the source's own selection excludes
            if (provider.selectedGroups && provider.selectedGroups.size > 0 && !provider.selectedGroups.has(m.category_name)) {
                return null;
            }

            // PERMISSION CHECK: Filter by movie category if strict movieGroups (or legacy groups) are defined
            if (allowedSources) {
                const perms = allowedSources[m.provider_id];
                if (perms && perms.allowed) {
                    if (perms.allMovieGroups !== undefined) {
                        if (!perms.allMovieGroups) {
                            const allowedMovieGroups = Array.isArray(perms.movieGroups) ? perms.movieGroups : [];
                            if (!allowedMovieGroups.includes(m.category_name)) {
                                return null;
                            }
                        }
                    } else {
                        const allowedGroups = perms.groups || [];
                        // Legacy fallback: If whitelist exists (length > 0) AND this category is NOT in it, skip
                        if (allowedGroups.length > 0 && !allowedGroups.includes(m.category_name)) {
                            return null;
                        }
                    }
                }
            }

            const ext = m.container_extension || 'mp4';
            // Build the full playable URL
            const url = `${provider.baseUrl}/movie/${provider.username}/${provider.password}/${m.stream_id}.${ext}`;
            return {
                id: m.provider_unique_id, // Use the stable provider_unique_id
                name: m.name,
                year: m.year,
                description: m.description,
                logo: m.logo,
                tmdb_id: m.tmdb_id,
                imdb_id: m.imdb_id,
                director: m.director || null,
                cast: m.cast || null,
                genre: m.genre || null,
                rating: m.rating || null,
                duration: m.duration || null,
                duration_secs: m.duration_secs || null,
                release_date: m.release_date || null,
                country: m.country || null,
                backdrop_url: m.backdrop_url || null,
                youtube_trailer: m.youtube_trailer || null,
                provider_id: m.provider_id,
                stream_id: m.stream_id,
                container_extension: ext,
                url: url, // The all-important URL
                type: 'movie',
                group: m.category_name
            };
        }).filter(Boolean); // Filter out null entries
        console.log(`[API_VOD] Fetched ${processedMovies.length} movies from DB.`);

        // 3. Fetch all series headers from active providers
        // Added r.provider_id to SELECT so we can filter permissions
        const seriesQuery = `
            SELECT DISTINCT s.provider_unique_id, s.name, s.year, s.description, s.logo, s.tmdb_id, s.imdb_id, s.category_name,
                   s.director, s.cast, s.genre, s.rating, s.release_date, s.country, s.backdrop_url, s.youtube_trailer,
                   r.provider_id
            FROM series s
            JOIN provider_series_relations r ON s.id = r.series_id
            WHERE r.provider_id IN (${providerIdPlaceholders})
            ORDER BY s.name
        `;
        const seriesList = await dbAll(db, seriesQuery, activeProviderIds);

        // Process series headers with permission checks
        const processedSeries = seriesList.map(series => {
            const seriesProvider = providerMap.get(series.provider_id);
            if (!seriesProvider) return null;

            // SOURCE GROUP FILTER: skip categories the source's own selection excludes
            if (seriesProvider.selectedGroups && seriesProvider.selectedGroups.size > 0 && !seriesProvider.selectedGroups.has(series.category_name)) {
                return null;
            }

            // PERMISSION CHECK: Filter by series category if strict seriesGroups (or legacy groups) are defined
            if (allowedSources) {
                const perms = allowedSources[series.provider_id];
                if (perms && perms.allowed) {
                    if (perms.allSeriesGroups !== undefined) {
                        if (!perms.allSeriesGroups) {
                            const allowedSeriesGroups = Array.isArray(perms.seriesGroups) ? perms.seriesGroups : [];
                            if (!allowedSeriesGroups.includes(series.category_name)) {
                                return null;
                            }
                        }
                    } else {
                        const allowedGroups = perms.groups || [];
                        // Legacy fallback: If whitelist exists (length > 0) AND this category is NOT in it, skip
                        if (allowedGroups.length > 0 && !allowedGroups.includes(series.category_name)) {
                            return null;
                        }
                    }
                }
            }

            return {
                ...series,
                type: 'series',
                id: series.provider_unique_id, // Use the stable provider_unique_id
                group: series.category_name
                // seasons property removed as it is lazy loaded
            };
        }).filter(Boolean);

        console.log(`[API_VOD] Processed ${processedSeries.length} series headers (filtered). Episodes will be lazy-loaded.`);

        // 5. Respond
        // 5. Respond
        // FIX: Derive categories from the filtered content to ensure we only show relevant groups
        const uniqueCategories = new Set();
        processedMovies.forEach(m => {
            if (m.group) uniqueCategories.add(m.group);
        });
        processedSeries.forEach(s => {
            if (s.group) uniqueCategories.add(s.group);
        });

        const categoryNames = Array.from(uniqueCategories).sort();

        res.json({
            movies: processedMovies,
            series: processedSeries,
            categories: categoryNames
        });

    } catch (error) {
        console.error(`[API_VOD] Error fetching VOD library from DB: ${error.message}`, error);
        res.status(500).json({ error: "Could not retrieve VOD library from database." });
    }
});

// --- VOD Duration Probing with In-Memory Cache ---
const vodDurationCache = new Map();

async function getStreamDurationSeconds(streamUrl, userAgentHeader) {
    if (!isValidHttpStreamUrl(streamUrl)) return null;
    if (vodDurationCache.has(streamUrl)) {
        return vodDurationCache.get(streamUrl);
    }
    return new Promise((resolve) => {
        const args = [];
        if (userAgentHeader) {
            const cleanUa = String(userAgentHeader).replace(/[\r\n\0]/g, '');
            if (cleanUa) {
                args.push('-user_agent', cleanUa);
            }
        }
        args.push(
            '-v', 'error',
            '-show_entries', 'format=duration',
            '-of', 'default=noprint_wrappers=1:nokey=1',
            '-i', streamUrl
        );
        execFile('ffprobe', args, { timeout: 8000, windowsHide: true }, (error, stdout) => {
            if (error || !stdout) {
                return resolve(null);
            }
            const duration = parseFloat(stdout.trim());
            if (!isNaN(duration) && duration > 0) {
                const rounded = Math.round(duration);
                vodDurationCache.set(streamUrl, rounded);
                if (vodDurationCache.size > 1000) {
                    const firstKey = vodDurationCache.keys().next().value;
                    vodDurationCache.delete(firstKey);
                }
                resolve(rounded);
            } else {
                resolve(null);
            }
        });
    });
}

router.post('/api/vod/duration', requireAuth, async (req, res) => {
    const { url } = req.body || {};
    if (!url || !isValidHttpStreamUrl(url)) {
        return res.status(400).json({ error: "Invalid or missing 'url' parameter. Must be a valid http(s) URL." });
    }
    try {
        const settings = getSettings();
        const activeUserAgent = settings.userAgents.find(ua => ua.id === settings.activeUserAgentId)?.value || 'VLC/3.0.20 (Linux; x86_64)';
        const duration = await getStreamDurationSeconds(url, activeUserAgent);
        res.json({ duration });
    } catch (err) {
        console.error('[API_VOD] Error probing stream duration:', err.message);
        res.json({ duration: null });
    }
});

// --- NEW: Lazy Loading Endpoint for Series Details ---
router.get('/api/vod/series/:seriesId', requireAuth, async (req, res) => {
    const seriesIdParam = req.params.seriesId;

    console.log(`[API_VOD_SERIES] Request received for Series ID: ${seriesIdParam}`);

    try {
        // 1. Fetch basic series info using the provider_unique_id
        const seriesInfo = await dbGet(db, "SELECT * FROM series WHERE provider_unique_id = ?", [seriesIdParam]);
        if (!seriesInfo) {
            return res.status(404).json({ error: 'Series not found.' });
        }
        const numericSeriesId = seriesInfo.id; // Get the internal numeric ID for relations

        // 2. Fetch relation and provider configuration
        const relation = await dbGet(db, "SELECT provider_id, external_series_id FROM provider_series_relations WHERE series_id = ? LIMIT 1", [numericSeriesId]);
        const settings = getSettings();
        const providerConfig = relation ? (settings.m3uSources || []).find(s => s.id === relation.provider_id) : null;
        const providerName = providerConfig?.name || 'Unknown Source';

        // CHECK PERMISSIONS
        if (relation) {
            let permitted = true;
            try {
                const user = await dbGet(db, "SELECT allowed_sources FROM users WHERE id = ?", [req.session.userId]);
                if (user && user.allowed_sources) {
                    const allowedSources = JSON.parse(user.allowed_sources);
                    if (allowedSources[relation.provider_id] && !allowedSources[relation.provider_id].allowed) {
                        console.warn(`[API_VOD_SERIES] Access denied for user ${req.session.username} to provider ${relation.provider_id}`);
                        permitted = false;
                    }
                    if (!allowedSources[relation.provider_id]) {
                        console.warn(`[API_VOD_SERIES] Access denied (not in list) for user ${req.session.username} to provider ${relation.provider_id}`);
                        permitted = false;
                    }
                }
            } catch (dbErr) {
                console.error("[API_VOD] Error checking user permissions:", dbErr);
            }

            if (!permitted && !req.session.isAdmin) {
                return res.status(403).json({ error: "Access denied to this series." });
            }
        }

        // 3. Check if episodes exist in DB
        const existingEpisodes = await dbAll(db, `
            SELECT e.*, r.provider_id, r.provider_stream_id, r.container_extension
            FROM episodes e
            JOIN provider_episode_relations r ON e.id = r.episode_id
            WHERE e.series_id = ?
            ORDER BY e.season_num, e.episode_num
        `, [numericSeriesId]);

        let episodesToReturn = existingEpisodes;
        const needsEpisodeFetch = existingEpisodes.length === 0 || existingEpisodes.some(ep => !ep.duration && !ep.duration_secs);

        // 4. If no episodes in DB or missing metadata, fetch from XC API and save/update
        if (needsEpisodeFetch && relation && providerConfig && providerConfig.type === 'xc' && providerConfig.xc_data) {
            console.log(`[API_VOD_SERIES] Fetching details and episode metadata from provider for Series ID ${numericSeriesId}...`);

            let xcInfo;
            try {
                xcInfo = JSON.parse(providerConfig.xc_data);
            } catch (e) { }

            if (xcInfo && xcInfo.server && xcInfo.username && xcInfo.password) {
                const activeUserAgent = settings.userAgents?.find(ua => ua.id === settings.activeUserAgentId)?.value || 'VLC/3.0.20 (Linux; x86_64)';
                        const client = new XtreamClient(xcInfo.server, xcInfo.username, xcInfo.password, activeUserAgent);
                        let seriesDetails = null;
                        try {
                            seriesDetails = await client.getSeriesInfo(relation.external_series_id);
                        } catch (xcError) {
                            console.error(`[API_VOD_SERIES] XC Client error for series ${numericSeriesId}: ${xcError.message}`);
                        }

                        if (seriesDetails && seriesDetails.info) {
                            const sInfo = seriesDetails.info;
                            const director = sInfo.director || seriesInfo.director || null;
                            const cast = sInfo.cast || sInfo.actors || seriesInfo.cast || null;
                            const genre = sInfo.genre || seriesInfo.genre || null;
                            const rating = sInfo.rating || sInfo.rating_5based || seriesInfo.rating || null;
                            const releaseDate = sInfo.releaseDate || sInfo.release_date || seriesInfo.release_date || null;
                            const country = sInfo.country || seriesInfo.country || null;
                            const youtubeTrailer = sInfo.youtube_trailer || seriesInfo.youtube_trailer || null;
                            const tmdbId = sInfo.tmdb_id || sInfo.tmdb || seriesInfo.tmdb_id || null;
                            const imdbId = sInfo.imdb_id || sInfo.imdb || seriesInfo.imdb_id || null;
                            let backdrop = null;
                            if (Array.isArray(sInfo.backdrop_path) && sInfo.backdrop_path.length > 0) {
                                backdrop = sInfo.backdrop_path[0];
                            } else if (typeof sInfo.backdrop_path === 'string' && sInfo.backdrop_path.trim()) {
                                backdrop = sInfo.backdrop_path.trim();
                            } else if (sInfo.cover) {
                                backdrop = sInfo.cover;
                            }
                            const backdropUrl = backdrop || seriesInfo.backdrop_url || null;

                            db.run(`UPDATE series SET 
                                director = COALESCE(?, director), 
                                cast = COALESCE(?, cast),
                                genre = COALESCE(?, genre),
                                rating = COALESCE(?, rating),
                                release_date = COALESCE(?, release_date),
                                country = COALESCE(?, country),
                                backdrop_url = COALESCE(?, backdrop_url),
                                youtube_trailer = COALESCE(?, youtube_trailer),
                                tmdb_id = COALESCE(?, tmdb_id),
                                imdb_id = COALESCE(?, imdb_id)
                                WHERE id = ?`,
                                [director, cast, genre, rating, releaseDate, country, backdropUrl, youtubeTrailer, tmdbId, imdbId, numericSeriesId],
                                () => { }
                            );
                            seriesInfo.director = director || seriesInfo.director;
                            seriesInfo.cast = cast || seriesInfo.cast;
                            seriesInfo.genre = genre || seriesInfo.genre;
                            seriesInfo.rating = rating || seriesInfo.rating;
                            seriesInfo.release_date = releaseDate || seriesInfo.release_date;
                            seriesInfo.country = country || seriesInfo.country;
                            seriesInfo.backdrop_url = backdropUrl || seriesInfo.backdrop_url;
                            seriesInfo.youtube_trailer = youtubeTrailer || seriesInfo.youtube_trailer;
                            seriesInfo.tmdb_id = tmdbId || seriesInfo.tmdb_id;
                            seriesInfo.imdb_id = imdbId || seriesInfo.imdb_id;
                        }

                        if (seriesDetails && seriesDetails.episodes && typeof seriesDetails.episodes === 'object') {
                            console.log(`[API_VOD_SERIES] Processing episodes and metadata from provider for Series ID ${numericSeriesId}...`);
                            const episodeInsertStmt = db.prepare(`INSERT OR IGNORE INTO episodes (series_id, season_num, episode_num, name, description, air_date, duration, duration_secs, tmdb_id, imdb_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`);
                            const episodeRelationInsertStmt = db.prepare(`INSERT OR IGNORE INTO provider_episode_relations (provider_id, episode_id, provider_stream_id, container_extension, last_seen) VALUES (?, ?, ?, ?, ?)`);
                            const lastSeen = new Date().toISOString();

                            await dbRun(db, "BEGIN TRANSACTION");
                            try {
                                for (const seasonNum in seriesDetails.episodes) {
                                    const epList = seriesDetails.episodes[seasonNum];
                                    if (!Array.isArray(epList)) continue;
                                    for (const epData of epList) {
                                        const actualSeason = epData.season !== undefined ? epData.season : parseInt(seasonNum, 10);
                                        const actualEpisode = epData.episode_num !== undefined ? epData.episode_num : 1;
                                        const durationSecs = parseInt(epData.info?.duration_secs || epData.duration_secs || 0, 10) || null;
                                        const durationStr = epData.info?.duration || epData.duration || (durationSecs ? `${Math.floor(durationSecs / 60)} min` : null);
                                        const airDate = epData.info?.releasedate || epData.info?.air_date || epData.releasedate || epData.air_date || null;
                                        const plot = epData.info?.plot || epData.plot || null;
                                        const title = epData.title || epData.name || `Episode ${actualEpisode}`;

                                        let episodeId;
                                        const existingEp = await dbGet(db, `SELECT id, duration, duration_secs, air_date FROM episodes WHERE series_id = ? AND season_num = ? AND episode_num = ?`, [numericSeriesId, actualSeason, actualEpisode]);

                                        if (existingEp) {
                                            episodeId = existingEp.id;
                                            if ((durationSecs || durationStr || airDate) && (!existingEp.duration && !existingEp.duration_secs)) {
                                                await new Promise((resolve) => {
                                                    db.run("UPDATE episodes SET duration = COALESCE(?, duration), duration_secs = COALESCE(?, duration_secs), air_date = COALESCE(air_date, ?) WHERE id = ?",
                                                        [durationStr, durationSecs, airDate, episodeId],
                                                        () => resolve()
                                                    );
                                                });
                                            }
                                        } else {
                                            const epResult = await new Promise((resolve, reject) => {
                                                episodeInsertStmt.run(numericSeriesId, actualSeason, actualEpisode, title, plot, airDate, durationStr, durationSecs, null, null, function (err) {
                                                    if (err) reject(err);
                                                    else resolve(this);
                                                });
                                            });
                                            episodeId = epResult.lastID;
                                        }

                                        await new Promise((resolve, reject) => {
                                            episodeRelationInsertStmt.run(relation.provider_id, episodeId, String(epData.id), epData.container_extension || 'mp4', lastSeen, function (err) {
                                                if (err) reject(err);
                                                else resolve(this);
                                            });
                                        });
                                    }
                                }
                                await dbRun(db, "COMMIT");
                                console.log(`[API_VOD_SERIES] Successfully updated episodes and metadata for Series ID ${numericSeriesId}.`);
                            } catch (dbError) {
                                await dbRun(db, "ROLLBACK");
                                console.error(`[API_VOD_SERIES] DB Error saving episodes for Series ID ${numericSeriesId}: ${dbError.message}`);
                            } finally {
                                episodeInsertStmt.finalize();
                                episodeRelationInsertStmt.finalize();
                            }

                            episodesToReturn = await dbAll(db, `
                                SELECT e.*, r.provider_id, r.provider_stream_id, r.container_extension
                                FROM episodes e
                                JOIN provider_episode_relations r ON e.id = r.episode_id
                                WHERE e.series_id = ?
                                ORDER BY e.season_num, e.episode_num
                            `, [numericSeriesId]);
                        }
                    }
            } else {
                console.log(`[API_VOD_SERIES] Found ${existingEpisodes.length} episodes with metadata in DB for Series ID ${numericSeriesId}.`);
            }

            // 5. Build the response structure
            const seasons = new Map();
            const activeXcProviders = (settings.m3uSources || []).filter(s => s.isActive && s.type === 'xc');
            const providerMap = new Map();
        activeXcProviders.forEach(p => {
            try {
                const xcInfo = JSON.parse(p.xc_data);
                const url = new URL(xcInfo.server);
                providerMap.set(p.id, {
                    baseUrl: `${url.protocol}//${url.host}`,
                    username: xcInfo.username,
                    password: xcInfo.password
                });
            } catch (e) { /* ignore */ }
        });

        episodesToReturn.forEach(ep => {
            const provider = providerMap.get(ep.provider_id);
            if (!provider) return;

            const ext = ep.container_extension || 'mp4';
            const epUrl = `${provider.baseUrl}/series/${provider.username}/${provider.password}/${ep.provider_stream_id}.${ext}`;
            const seasonNum = ep.season_num;

            if (!seasons.has(seasonNum)) {
                seasons.set(seasonNum, []);
            }
            seasons.get(seasonNum).push({
                id: String(ep.id),
                name: ep.name,
                description: ep.description,
                air_date: ep.air_date,
                duration: ep.duration,
                duration_secs: ep.duration_secs,
                tmdb_id: ep.tmdb_id,
                season: ep.season_num,
                episode: ep.episode_num,
                url: epUrl
            });
        });

        const finalSeriesData = {
            ...seriesInfo,
            director: seriesInfo.director || null,
            cast: seriesInfo.cast || null,
            genre: seriesInfo.genre || null,
            rating: seriesInfo.rating || null,
            release_date: seriesInfo.release_date || null,
            country: seriesInfo.country || null,
            backdrop_url: seriesInfo.backdrop_url || null,
            youtube_trailer: seriesInfo.youtube_trailer || null,
            tmdb_id: seriesInfo.tmdb_id || null,
            imdb_id: seriesInfo.imdb_id || null,
            id: seriesInfo.provider_unique_id, // Use the stable provider_unique_id
            type: 'series',
            group: seriesInfo.category_name,
            provider_id: relation?.provider_id || null,
            provider_name: providerName,
            seasons: Object.fromEntries(seasons)
        };

        res.json(finalSeriesData);

    } catch (error) {
        console.error(`[API_VOD_SERIES] Error fetching details for Series ID ${seriesIdParam}: ${error.message}`, error);
        res.status(500).json({ error: "Could not retrieve series details." });
    }
});
// --- END SERIES ENDPOINT ---

// --- NEW: Lazy Loading Endpoint for Movie Details ---
router.get('/api/vod/movie/:movieId', requireAuth, async (req, res) => {
    const movieIdParam = req.params.movieId;
    console.log(`[API_VOD_MOVIE] Request received for Movie ID: ${movieIdParam}`);

    try {
        // 1. Fetch basic movie info using provider_unique_id
        const movieInfo = await dbGet(db, "SELECT * FROM movies WHERE provider_unique_id = ?", [movieIdParam]);
        if (!movieInfo) {
            return res.status(404).json({ error: 'Movie not found.' });
        }
        const numericMovieId = movieInfo.id;

        // 2. Fetch relation
        const relation = await dbGet(db, "SELECT provider_id, stream_id, container_extension FROM provider_movie_relations WHERE movie_id = ? LIMIT 1", [numericMovieId]);

        const settings = getSettings();
        const providerConfig = relation ? (settings.m3uSources || []).find(s => s.id === relation.provider_id) : null;
        const providerName = providerConfig?.name || 'Unknown Source';

        // CHECK PERMISSIONS
        if (relation) {
            let permitted = true;
            try {
                const user = await dbGet(db, "SELECT allowed_sources FROM users WHERE id = ?", [req.session.userId]);
                if (user && user.allowed_sources) {
                    const allowedSources = JSON.parse(user.allowed_sources);
                    if (allowedSources[relation.provider_id] && !allowedSources[relation.provider_id].allowed) {
                        permitted = false;
                    }
                    if (!allowedSources[relation.provider_id]) {
                        permitted = false;
                    }
                }
            } catch (dbErr) {
                console.error("[API_VOD_MOVIE] Error checking permissions:", dbErr);
            }
            if (!permitted && !req.session.isAdmin) {
                return res.status(403).json({ error: "Access denied to this movie source." });
            }
        }

        // 3. Check if rich metadata needs to be fetched from provider
        const needsMetadataFetch = !movieInfo.director || !movieInfo.cast || !movieInfo.duration_secs || !movieInfo.genre || !movieInfo.backdrop_url;

        if (needsMetadataFetch && relation && providerConfig && providerConfig.type === 'xc' && providerConfig.xc_data) {
            console.log(`[API_VOD_MOVIE] Fetching rich metadata from provider for Movie ID ${numericMovieId} (Stream ID: ${relation.stream_id})...`);
            let xcInfo;
            try {
                xcInfo = JSON.parse(providerConfig.xc_data);
            } catch (e) { }

            if (xcInfo && xcInfo.server && xcInfo.username && xcInfo.password) {
                const activeUserAgent = settings.userAgents?.find(ua => ua.id === settings.activeUserAgentId)?.value || 'VLC/3.0.20 (Linux; x86_64)';
                const client = new XtreamClient(xcInfo.server, xcInfo.username, xcInfo.password, activeUserAgent);
                let vodDetails = null;
                try {
                    vodDetails = await client.getVodInfo(relation.stream_id);
                } catch (xcErr) {
                    console.error(`[API_VOD_MOVIE] XC Client error for movie ${numericMovieId}: ${xcErr.message}`);
                }

                if (vodDetails && vodDetails.info) {
                    const info = vodDetails.info;
                    const director = info.director || movieInfo.director || null;
                    const cast = info.cast || info.actors || movieInfo.cast || null;
                    const genre = info.genre || movieInfo.genre || null;
                    const rating = info.rating || info.rating_5based || movieInfo.rating || null;
                    const releaseDate = info.release_date || info.releasedate || movieInfo.release_date || null;
                    const country = info.country || movieInfo.country || null;
                    const youtubeTrailer = info.youtube_trailer || movieInfo.youtube_trailer || null;
                    const tmdbId = info.tmdb_id || movieInfo.tmdb_id || null;
                    const imdbId = info.imdb_id || info.imdb || movieInfo.imdb_id || null;
                    const plot = info.plot || info.description || movieInfo.description || null;

                    // Backdrop path
                    let backdrop = null;
                    if (Array.isArray(info.backdrop_path) && info.backdrop_path.length > 0) {
                        backdrop = info.backdrop_path[0];
                    } else if (typeof info.backdrop_path === 'string' && info.backdrop_path.trim()) {
                        backdrop = info.backdrop_path.trim();
                    } else if (info.movie_image) {
                        backdrop = info.movie_image;
                    } else if (info.cover_big) {
                        backdrop = info.cover_big;
                    }
                    const backdropUrl = backdrop || movieInfo.backdrop_url || null;

                    // Duration formatting
                    let durationSecs = parseInt(info.duration_secs || 0, 10) || null;
                    if (!durationSecs && info.episode_run_time) {
                        const parsedMins = parseInt(info.episode_run_time, 10);
                        if (!isNaN(parsedMins) && parsedMins > 0) durationSecs = parsedMins * 60;
                    }
                    let durationStr = info.duration || null;
                    if (!durationStr && durationSecs) {
                        const h = Math.floor(durationSecs / 3600);
                        const m = Math.floor((durationSecs % 3600) / 60);
                        durationStr = h > 0 ? `${h}h ${m}m` : `${m}m`;
                    }

                    // Save to SQLite
                    await new Promise((resolve) => {
                        db.run(`UPDATE movies SET 
                            director = COALESCE(?, director),
                            cast = COALESCE(?, cast),
                            genre = COALESCE(?, genre),
                            rating = COALESCE(?, rating),
                            duration = COALESCE(?, duration),
                            duration_secs = COALESCE(?, duration_secs),
                            release_date = COALESCE(?, release_date),
                            country = COALESCE(?, country),
                            backdrop_url = COALESCE(?, backdrop_url),
                            youtube_trailer = COALESCE(?, youtube_trailer),
                            tmdb_id = COALESCE(?, tmdb_id),
                            imdb_id = COALESCE(?, imdb_id),
                            description = COALESCE(?, description)
                            WHERE id = ?`,
                            [director, cast, genre, rating, durationStr, durationSecs, releaseDate, country, backdropUrl, youtubeTrailer, tmdbId, imdbId, plot, numericMovieId],
                            () => resolve()
                        );
                    });

                    movieInfo.director = director;
                    movieInfo.cast = cast;
                    movieInfo.genre = genre;
                    movieInfo.rating = rating;
                    movieInfo.duration = durationStr;
                    movieInfo.duration_secs = durationSecs;
                    movieInfo.release_date = releaseDate;
                    movieInfo.country = country;
                    movieInfo.backdrop_url = backdropUrl;
                    movieInfo.youtube_trailer = youtubeTrailer;
                    movieInfo.tmdb_id = tmdbId;
                    movieInfo.imdb_id = imdbId;
                    movieInfo.description = plot;
                }
            }
        }

        // Build full playable URL
        let streamUrl = '';
        if (relation && providerConfig && providerConfig.type === 'xc' && providerConfig.xc_data) {
            try {
                const xcInfo = JSON.parse(providerConfig.xc_data);
                const urlObj = new URL(xcInfo.server);
                const baseUrl = `${urlObj.protocol}//${urlObj.host}`;
                const ext = relation.container_extension || 'mp4';
                streamUrl = `${baseUrl}/movie/${xcInfo.username}/${xcInfo.password}/${relation.stream_id}.${ext}`;
            } catch (e) { }
        }

        const finalMovieData = {
            ...movieInfo,
            id: movieInfo.provider_unique_id,
            type: 'movie',
            group: movieInfo.category_name,
            url: streamUrl,
            provider_id: relation?.provider_id || null,
            provider_name: providerName,
            stream_id: relation?.stream_id || null,
            container_extension: relation?.container_extension || 'mp4',
            tmdb_id: movieInfo.tmdb_id || null,
            imdb_id: movieInfo.imdb_id || null
        };

        res.json(finalMovieData);

    } catch (error) {
        console.error(`[API_VOD_MOVIE] Error fetching details for Movie ID ${movieIdParam}: ${error.message}`, error);
        res.status(500).json({ error: "Could not retrieve movie details." });
    }
});
// --- END MOVIE ENDPOINT ---

// --- NEW: VOD Categories Endpoint ---
router.get('/api/vod/categories', requireAuth, async (req, res) => {
    console.log('[API_VOD] Request received for /api/vod/categories');
    try {
        const settings = getSettings();
        const activeProviders = (settings.m3uSources || []).filter(s => s.isActive);
        const hasFiltering = activeProviders.some(p => p.selectedGroups && p.selectedGroups.length > 0);
        let allowedGroups = null;
        if (hasFiltering) {
            allowedGroups = new Set();
            activeProviders.forEach(p => {
                if (Array.isArray(p.selectedGroups) && p.selectedGroups.length > 0) {
                    p.selectedGroups.forEach(g => allowedGroups.add(g));
                }
            });
        }

        const categories = await dbAll(db, "SELECT category_name FROM vod_categories ORDER BY category_name");
        let categoryNames = categories.map(cat => cat.category_name).filter(Boolean);
        if (allowedGroups && allowedGroups.size > 0) {
            categoryNames = categoryNames.filter(c => allowedGroups.has(c));
        }
        res.json({ success: true, categories: categoryNames });
    } catch (error) {
        console.error(`[API_VOD] Error fetching VOD categories: ${error.message}`, error);
        res.status(500).json({ error: "Could not retrieve VOD categories." });
    }
});

module.exports = router;
