/**
 * i18n.js
 * Lightweight UI translation layer.
 *
 * The UI is authored in English (index.html and JS templates). Rather than rewriting every string as a key,
 * this module translates the rendered DOM: text nodes and user-facing attributes are looked up in a
 * dictionary keyed by the English source text, and a MutationObserver translates content added later
 * (toasts, modals, tables, dynamic lists). Untranslated strings simply stay in English.
 *
 * The language is stored per device (localStorage) and defaults to French. Content coming from sources
 * (channel names, programme titles and descriptions, VOD titles) is never translated.
 */

const STORAGE_KEY = 'viniplay_language';
export const SUPPORTED_LANGUAGES = { fr: 'Français', en: 'English' };
const DEFAULT_LANGUAGE = 'fr';

export const getLanguage = () => {
    try {
        const v = localStorage.getItem(STORAGE_KEY);
        return v && SUPPORTED_LANGUAGES[v] ? v : DEFAULT_LANGUAGE;
    } catch (e) {
        return DEFAULT_LANGUAGE;
    }
};

export const setLanguage = (lang) => {
    if (!SUPPORTED_LANGUAGES[lang]) return;
    try { localStorage.setItem(STORAGE_KEY, lang); } catch (e) { /* ignore */ }
};

const LOCALES = { fr: 'fr-FR', en: 'en-US' };

// --- French dictionary: English source text -> French ---
const FR = {
    // Header, navigation, common actions
    'TV Guide': 'Guide TV', 'Multi-View': 'Multi-écran', 'Player': 'Lecteur', 'DVR': 'Enregistreur', 'VODs': 'VOD',
    'Activity': 'Activité', 'Notifications': 'Rappels', 'Settings': 'Réglages', 'Logout': 'Déconnexion',
    'Open in browser': 'Ouvrir dans le navigateur', 'Open ViniPlay in a new browser tab': 'Ouvrir ViniPlay dans un nouvel onglet',
    'Cancel': 'Annuler', 'Close': 'Fermer', 'Confirm': 'Confirmer', 'Save': 'Enregistrer', 'Save Changes': 'Enregistrer les modifications',
    'Delete': 'Supprimer', 'Edit': 'Modifier', 'Reset': 'Réinitialiser', 'Refresh': 'Actualiser', 'Load': 'Charger', 'Play': 'Lire',
    'Stop': 'Arrêter', 'Resume': 'Reprendre', 'Exit': 'Quitter', 'New': 'Nouveau', 'Test': 'Tester', 'Actions': 'Actions',
    'Select All': 'Tout sélectionner', 'Deselect All': 'Tout désélectionner', 'Clear All': 'Tout effacer', 'All': 'Tout',
    'Loading...': 'Chargement…', 'Loading application...': 'Chargement de l\'application…', 'Search...': 'Rechercher…',
    'Close modal': 'Fermer', '✕ Close': '✕ Fermer', 'Save and Close': 'Enregistrer et fermer', 'Close and update': 'Fermer et mettre à jour',
    'Next': 'Suivant', 'Prev': 'Précédent', 'None': 'Aucun', 'Off': 'Désactivé', 'N/A': 'N/D', 'Required': 'Obligatoire', 'You': 'Vous',
    'Unavailable': 'Indisponible', 'Playing': 'En lecture', 'Today': 'Aujourd\'hui', 'to': 'à', 'Free': 'Libre', 'Auto': 'Auto',
    'Active': 'Actif', 'Disabled': 'Désactivé', 'Status': 'Statut', 'Type': 'Type', 'Name': 'Nom', 'Date': 'Date', 'Title': 'Titre',
    'Description': 'Description', 'Duration': 'Durée', 'File': 'Fichier', 'Stream': 'Flux', 'Channel': 'Chaîne', 'Channels': 'Chaînes',
    'User': 'Utilisateur', 'Username': 'Nom d\'utilisateur', 'Password': 'Mot de passe', 'Groups': 'Groupes', 'Sources': 'Sources',
    'Live': 'En direct', 'Live TV': 'TV en direct', 'Movies': 'Films', 'Series': 'Séries', 'Episodes': 'Épisodes', 'Programs': 'Programmes',

    // Login / setup
    'Login': 'Connexion', 'Welcome Back': 'Bon retour', 'Checking authentication...': 'Vérification de la connexion…',
    'Create Admin Account': 'Créer le compte administrateur', 'Create Admin & Login': 'Créer l\'administrateur et se connecter',
    'Admin Username': 'Nom de l\'administrateur', 'This is a one-time setup to secure your ViniPlay instance.': 'Configuration unique pour sécuriser votre instance ViniPlay.',
    'Enter password...': 'Saisir le mot de passe…', 'Server URL': 'URL du serveur', 'Change Server': 'Changer de serveur',
    'Invalid username or password.': 'Nom d\'utilisateur ou mot de passe incorrect.', 'Authentication error.': 'Erreur d\'authentification.',
    'Failed to connect to server for login.': 'Impossible de joindre le serveur pour la connexion.',
    'Failed to connect to server for setup.': 'Impossible de joindre le serveur pour la configuration.',
    'Failed to connect to authentication server.': 'Impossible de joindre le serveur d\'authentification.',
    'Failed to log out. Please try again.': 'Échec de la déconnexion. Réessayez.', 'Could not log out.': 'Déconnexion impossible.',
    'Administrator privileges required.': 'Droits administrateur requis.',
    'Your session has expired. Please log in again.': 'Votre session a expiré. Reconnectez-vous.',
    'Passwords are stored encrypted and cannot be shown.': 'Les mots de passe sont chiffrés et ne peuvent pas être affichés.',
    'Passwords are stored encrypted and cannot be shown. Leave blank to keep it, or type or generate a new one (copy it before saving).': 'Les mots de passe sont chiffrés et ne peuvent pas être affichés. Laissez vide pour le conserver, ou saisissez ou générez-en un nouveau (copiez-le avant d\'enregistrer).',
    'Leave blank to keep current password': 'Laisser vide pour conserver le mot de passe actuel',
    'Set a new password': 'Définir un nouveau mot de passe',
    'Hidden': 'Masqué',
    'No ViniPlay account matches this Jellyfin user.': 'Aucun compte ViniPlay ne correspond à cet utilisateur Jellyfin.',
    'Too many attempts. Please wait a few minutes.': 'Trop de tentatives. Patientez quelques minutes.',
    'Could not verify authentication status. Please check server connection.': 'Impossible de vérifier la connexion. Vérifiez l\'accès au serveur.',
    'User account no longer exists. Please log in again.': 'Ce compte n\'existe plus. Reconnectez-vous.',

    // TV Guide
    'Now': 'Maintenant', 'Jump to date': 'Aller à une date', 'Favs': 'Favoris', 'Recents': 'Récents', 'Favorites': 'Favoris',
    '★ Favorites': '★ Favoris', '🕒 Recents': '🕒 Récents', 'Toggle Favorites view': 'Afficher les favoris', 'Toggle Recents view': 'Afficher les chaînes récentes',
    'Sort channels': 'Trier les chaînes', 'Sort: Default': 'Tri : par défaut', 'Sort: Channel number': 'Tri : numéro', 'Sort: Theme': 'Tri : thème', 'Sort: Name A-Z': 'Tri : nom A-Z',
    'All Sources': 'Toutes les sources', 'All Groups': 'Tous les groupes', 'All Sources (Default)': 'Toutes les sources (défaut)', 'All Groups (Default)': 'Tous les groupes (défaut)',
    'Filter sources...': 'Filtrer les sources…', 'Filter groups...': 'Filtrer les groupes…', 'Search channels...': 'Rechercher une chaîne…',
    'No Data Loaded': 'Aucune donnée chargée', 'Go to the Settings tab to add and activate your M3U and EPG sources.': 'Allez dans Réglages pour ajouter et activer vos sources M3U et EPG.',
    'No matching groups found': 'Aucun groupe trouvé', 'No matching sources found': 'Aucune source trouvée', 'No groups found.': 'Aucun groupe trouvé.',
    'No channels found.': 'Aucune chaîne trouvée.', 'No channels match your filter': 'Aucune chaîne ne correspond au filtre', 'No results found.': 'Aucun résultat.',
    'Play Channel': 'Regarder la chaîne', 'Record': 'Enregistrer', 'Notify Me': 'Me rappeler', 'View in TV Guide': 'Voir dans le guide TV',
    'TV Guide updated.': 'Guide TV mis à jour.', 'Could not find the channel in the guide.': 'Chaîne introuvable dans le guide.',
    'Could not find the specific program in the guide\'s timeline.': 'Programme introuvable dans la grille du guide.',
    'Could not navigate to program: Guide did not load in time.': 'Impossible d\'aller au programme : le guide n\'a pas chargé à temps.',
    'An error occurred trying to find the program.': 'Erreur lors de la recherche du programme.',
    'Error: Could not find channel data for this program.': 'Erreur : données de chaîne introuvables pour ce programme.',
    'Error: Program details modal is missing. Please refresh the page.': 'Erreur : fenêtre de détails manquante. Rechargez la page.',
    'UI Error: Cannot display group filter.': 'Erreur d\'affichage du filtre de groupes.',
    'An unexpected error occurred while locating the channel element after scrolling.': 'Erreur inattendue lors de la localisation de la chaîne.',
    'Sources processed, but no guide data found.': 'Sources traitées, mais aucune donnée de guide trouvée.',
    'Sources processed. TV Guide updated!': 'Sources traitées. Guide TV mis à jour !', 'Sources Processed': 'Sources traitées',
    'Your sources have finished processing in the background. Would you like to update the TV Guide now?': 'Le traitement des sources est terminé. Mettre à jour le guide TV maintenant ?',
    'Processing Sources...': 'Traitement des sources…', 'Process Sources & View Guide': 'Traiter les sources et afficher le guide',
    'Continue in the background': 'Continuer en arrière-plan', 'Processing continued in the background.': 'Le traitement continue en arrière-plan.',
    'Search All Channels & Programs (ignore group filter)': 'Toutes les chaînes et programmes (ignorer le filtre)',
    'Search All Channels (ignore group filter)': 'Toutes les chaînes (ignorer le filtre)',
    'Search Channels & Programs (in filtered group)': 'Chaînes et programmes (groupe filtré)',
    'Search Channels Only (in filtered group)': 'Chaînes uniquement (groupe filtré)',

    // Player
    'Toggle Fullscreen': 'Plein écran', 'Fullscreen': 'Plein écran', 'Picture-in-Picture': 'Image dans l\'image', 'Playing in PiP': 'Lecture en image dans l\'image',
    'Mute / Unmute': 'Couper / rétablir le son', 'Volume': 'Volume', 'Play / Pause': 'Lecture / pause', 'Play/Pause': 'Lecture / pause',
    'Stop playback': 'Arrêter la lecture', 'Jump to live edge': 'Revenir au direct', 'Rewind 15 seconds': 'Reculer de 15 s', 'Rewind 60 seconds': 'Reculer de 60 s',
    'Forward 15 seconds': 'Avancer de 15 s', 'Forward 60 seconds': 'Avancer de 60 s', 'Start Over': 'Reprendre au début', 'Timeshift Playing': 'Lecture en différé',
    'Audio Tracks': 'Pistes audio', 'Subtitles': 'Sous-titres', 'Toggle closed captions': 'Sous-titres', 'Choose stream audio language': 'Langue audio du flux',
    'Audio Only Mode': 'Mode audio seul', 'Audio-Only Mode': 'Mode audio seul', 'Toggle Audio Only Mode': 'Mode audio seul',
    'Audio Only mode active. Screen can be locked.': 'Mode audio seul actif. Vous pouvez verrouiller l\'écran.', 'Audio track switched': 'Piste audio changée',
    'Background & lock screen playback': 'Lecture en arrière-plan et écran verrouillé', 'Restore Video': 'Rétablir la vidéo', 'Resume Video': 'Reprendre la vidéo',
    'Resumed video playback.': 'Lecture vidéo reprise.', 'Lock Player Controls': 'Verrouiller les commandes', 'Lock Screen Controls': 'Verrouiller les commandes',
    'Prevent accidental taps': 'Éviter les appuis accidentels', 'Tap to Unlock': 'Toucher pour déverrouiller',
    'Player locked. Tap unlock button to restore controls.': 'Lecteur verrouillé. Touchez le cadenas pour rétablir les commandes.', 'Player unlocked.': 'Lecteur déverrouillé.',
    'Toggle Stream Info': 'Infos du flux', 'Stream Diagnostics': 'Diagnostic du flux', 'Bitrate, resolution, dropped frames': 'Débit, résolution, images perdues',
    'Cast to Device': 'Caster vers un appareil', 'Cast to device': 'Caster vers un appareil', 'Chromecast or smart display': 'Chromecast ou écran connecté',
    'Return video to ViniPlay player': 'Revenir au lecteur ViniPlay', 'Copy Stream Link': 'Copier le lien du flux',
    'Copy stream link to clipboard (for VLC, IINA, external players)': 'Copier le lien du flux (VLC, IINA, lecteurs externes)',
    'Copy stream link (for VLC/external players)': 'Copier le lien du flux (VLC / lecteurs externes)',
    'Stream link copied to clipboard (ready for VLC/external players)': 'Lien du flux copié (prêt pour VLC / lecteurs externes)',
    'Could not copy link to clipboard.': 'Impossible de copier le lien.', 'No stream URL available to copy.': 'Aucun lien de flux à copier.',
    'Refresh Stream': 'Recharger le flux', 'Refreshing stream...': 'Rechargement du flux…', 'No active stream to refresh.': 'Aucun flux actif à recharger.',
    'Could not enter Picture-in-Picture.': 'Impossible de passer en image dans l\'image.', 'Picture-in-Picture window is unavailable in this view.': 'L\'image dans l\'image n\'est pas disponible ici.',
    'Your browser does not support Media Source Extensions (MSE).': 'Votre navigateur ne prend pas en charge Media Source Extensions (MSE).',
    'Your browser does not support the technology required to play this file type.': 'Votre navigateur ne peut pas lire ce type de fichier.',
    'Your browser does not support HLS timeshift playback.': 'Votre navigateur ne prend pas en charge le différé HLS.',
    'Could not load timeshift stream. Retrying...': 'Impossible de charger le différé. Nouvel essai…', 'Could not start timeshift stream.': 'Impossible de lancer le différé.',
    'Active stream profile not found in settings.': 'Profil de flux actif introuvable dans les réglages.',
    'Active stream profile or user agent not set. Please check settings.': 'Profil de flux ou user agent non défini. Vérifiez les réglages.',
    'Stream profile not found.': 'Profil de flux introuvable.', 'No media loaded.': 'Aucun média chargé.',
    'Cast functionality is not available. Please try reloading.': 'Le cast n\'est pas disponible. Rechargez la page.',
    'Casting session ended.': 'Session de cast terminée.', 'Not connected to a Cast device.': 'Aucun appareil de cast connecté.',
    'Could not initiate Cast session. See console for details.': 'Impossible de démarrer le cast.',
    'Failed to load media on Cast device. Check console.': 'Échec du chargement sur l\'appareil de cast.',
    'Failed to generate cast authentication token': 'Échec de la génération du jeton de cast',
    'Leave Player?': 'Quitter le lecteur ?', 'Leaving this page will stop the current stream. Are you sure?': 'Quitter cette page arrêtera le flux en cours. Continuer ?',

    // Direct player
    'Direct Stream Player': 'Lecteur de flux direct', 'Custom Stream': 'Flux personnalisé', 'Custom URL': 'URL personnalisée', 'My Custom Stream': 'Mon flux',
    'Stream URL': 'URL du flux', 'Stream URL (.m3u8, .ts, .mp4, .mkv)': 'URL du flux (.m3u8, .ts, .mp4, .mkv)', 'Load Stream': 'Charger le flux',
    'Direct Play': 'Lecture directe', 'Direct Play (Bypass server proxy/ffmpeg)': 'Lecture directe (sans proxy ni ffmpeg serveur)',
    'Enter a direct URL to any video stream or file (.m3u8, .ts, .mp4, .mkv, etc.). Use Direct Play for browser-native formats or uncheck to use server transcoding.': 'Saisissez l\'URL d\'un flux ou fichier vidéo (.m3u8, .ts, .mp4, .mkv…). La lecture directe convient aux formats lus nativement par le navigateur ; décochez-la pour passer par le transcodage du serveur.',
    'Recent Links': 'Liens récents', 'No recent links. Played streams will appear here.': 'Aucun lien récent. Les flux lus apparaîtront ici.',
    'Delete Link': 'Supprimer le lien', 'Link removed from recents.': 'Lien retiré des récents.', 'Stream Log': 'Journal du flux',
    'Please enter a stream URL': 'Saisissez une URL de flux', 'Please enter a stream URL.': 'Saisissez une URL de flux.',

    // Multi-View
    'Add Slot': 'Ajouter un écran', 'Remove 1 Player Slot': 'Retirer un écran', 'Active Player Slots (Max 9)': 'Écrans actifs (max. 9)',
    'Clear all players': 'Vider tous les écrans', 'Click or drag channel to a slot': 'Cliquez ou glissez une chaîne vers un écran',
    'Click to Select Channel': 'Cliquez pour choisir une chaîne', 'Select Channel': 'Choisir une chaîne', 'Select a Channel': 'Choisir une chaîne',
    'Close Slot': 'Fermer l\'écran', 'Load Stream into Slot': 'Charger le flux dans l\'écran', 'No channel selected': 'Aucune chaîne sélectionnée',
    'Toggle Channel Drawer': 'Liste des chaînes', 'Close Channel Drawer': 'Fermer la liste des chaînes', 'Show/Hide Multi-View Toolbar': 'Afficher / masquer la barre multi-écran',
    'Toolbar': 'Barre d\'outils', 'Saved Layouts': 'Dispositions enregistrées', 'Saved Layouts...': 'Dispositions enregistrées…', 'Save Layout': 'Enregistrer la disposition',
    'Save Current Layout': 'Enregistrer la disposition actuelle', 'Layout Name': 'Nom de la disposition', 'Load Selected Layout': 'Charger la disposition',
    'Delete Selected Layout': 'Supprimer la disposition', 'Enter a name for the current grid layout.': 'Donnez un nom à la disposition actuelle.', 'e.g., Sports 2x2': 'ex. : Sports 2x2',
    'Saved Layouts, Pin Headers, Immersive & Clear All': 'Dispositions, en-têtes, mode immersif et vider', 'Pin Headers': 'Épingler les en-têtes',
    'Pin or Auto-Hide player header bars': 'Épingler ou masquer automatiquement les en-têtes', 'Immersive': 'Immersif', 'Exit Immersive Mode': 'Quitter le mode immersif',
    'Auto-Fill': 'Remplissage auto', 'Auto-Fit: Automatically arranges players to fill 100% of the screen': 'Ajustement auto : les lecteurs remplissent tout l\'écran',
    'Freeform': 'Libre', 'Free Resize': 'Redimensionnement libre', 'Freeform Mode: Freely move and resize windows with 24-row precision': 'Mode libre : déplacez et redimensionnez les fenêtres',
    '16:9 Locked': '16:9 verrouillé', 'Toggle Aspect Ratio Lock': 'Verrouiller le format', 'Maintain 16:9 when resizing': 'Conserver le 16:9 au redimensionnement',
    'Aspect Ratio': 'Format', 'Single Player': 'Lecteur unique', '2x2 Quad Grid (keeps active streams playing)': 'Grille 2x2 (garde les flux en cours)',
    '1 Large Primary + 3 Side Streams (keeps active streams playing)': '1 grand écran + 3 latéraux (garde les flux en cours)',
    'Promote / Swap with Primary Slot': 'Passer en écran principal', 'More Options': 'Plus d\'options', 'Layout saved successfully!': 'Disposition enregistrée !',
    'Layout deleted successfully.': 'Disposition supprimée.', 'Layout name cannot be empty.': 'Le nom de la disposition est obligatoire.',
    'Cannot save an empty layout.': 'Impossible d\'enregistrer une disposition vide.', 'Please select a layout to delete.': 'Choisissez une disposition à supprimer.',
    'Please select a saved layout first.': 'Choisissez d\'abord une disposition.', 'Selected layout not found.': 'Disposition introuvable.',
    'Could not load saved layouts.': 'Impossible de charger les dispositions.', 'Grid is already empty.': 'La grille est déjà vide.', 'No slots to remove.': 'Aucun écran à retirer.',
    'Delete Layout?': 'Supprimer la disposition ?', 'Are you sure you want to delete this saved layout?': 'Supprimer cette disposition ?',
    'Clear All Streams?': 'Arrêter tous les flux ?', 'This will stop all active streams and reset the Multi-View grid.': 'Tous les flux seront arrêtés et la grille réinitialisée.',
    'Leave Multi-View?': 'Quitter le multi-écran ?', 'Leaving this page will stop all streams and clear your current layout. Are you sure?': 'Quitter cette page arrêtera tous les flux et videra la disposition. Continuer ?',
    'Restore Session?': 'Restaurer la session ?', 'Would you like to restore your previous Multi-View session?': 'Restaurer votre précédente session multi-écran ?',
    'This will replace your current streams with the saved layout. Continue?': 'Vos flux actuels seront remplacés par la disposition enregistrée. Continuer ?',
    'MultiView · Live TV': 'Multi-écran · TV en direct', 'Quick Launch': 'Lancement rapide',

    // DVR
    'DVR & Recording': 'Enregistrement', 'DVR Library': 'Bibliothèque d\'enregistrements', 'Recordings': 'Enregistrements', 'Scheduled': 'Programmés',
    'Manual Timer': 'Minuterie manuelle', 'Schedule Manual Timer Recording': 'Programmer un enregistrement manuel', 'Schedule Recording': 'Programmer l\'enregistrement',
    'Edit Recording Schedule': 'Modifier l\'enregistrement', 'Edit Schedule': 'Modifier la programmation', 'Start Time': 'Début', 'End Time': 'Fin',
    'Start Early (mins)': 'Commencer en avance (min)', 'End Late (mins)': 'Finir en retard (min)', 'Recorded On': 'Enregistré le', 'File Size': 'Taille',
    'Search recordings...': 'Rechercher un enregistrement…', 'No recordings found.': 'Aucun enregistrement.', 'No recording history found.': 'Aucun historique d\'enregistrement.',
    'No upcoming recordings scheduled. Find a program in the TV Guide to record it.': 'Aucun enregistrement programmé. Choisissez un programme dans le guide TV pour l\'enregistrer.',
    'Manage and play your captured recordings': 'Gérez et lisez vos enregistrements',
    'Upcoming capture timers scheduled from the TV Guide or Manual Timer': 'Enregistrements à venir, programmés depuis le guide TV ou en manuel',
    'Log of past completed, stopped, or cancelled recording runs': 'Historique des enregistrements terminés, arrêtés ou annulés',
    'Recording Error': 'Erreur d\'enregistrement', 'The following error was reported by the recording engine:': 'Le moteur d\'enregistrement a signalé l\'erreur suivante :',
    'Conflict': 'Conflit', 'This recording conflicts with another scheduled recording.': 'Cet enregistrement est en conflit avec un autre.',
    'Multiple Captures Running': 'Plusieurs enregistrements en cours', 'Live DVR Chase Play': 'Lecture pendant l\'enregistrement', 'Watch Live (Chase Play)': 'Regarder en cours d\'enregistrement',
    'Play Recording': 'Lire l\'enregistrement', 'Delete Recording': 'Supprimer l\'enregistrement', 'Cancel Recording': 'Annuler l\'enregistrement', 'DVR Rec': 'Enreg.',
    'Cancel Recording?': 'Annuler l\'enregistrement ?', 'Stop Recording?': 'Arrêter l\'enregistrement ?', 'Delete Recording?': 'Supprimer l\'enregistrement ?',
    'Clear All Recordings?': 'Supprimer tous les enregistrements ?', 'Clear Scheduled Jobs?': 'Annuler les enregistrements programmés ?', 'Clear History?': 'Effacer l\'historique ?',
    'Remove From History?': 'Retirer de l\'historique ?', 'Remove From History': 'Retirer de l\'historique', 'Clear History': 'Effacer l\'historique',
    'Recording cancelled.': 'Enregistrement annulé.', 'Recording stopped.': 'Enregistrement arrêté.', 'Recording deleted.': 'Enregistrement supprimé.',
    'Manual recording scheduled successfully.': 'Enregistrement manuel programmé.', 'Schedule updated.': 'Programmation mise à jour.', 'Job removed from history.': 'Retiré de l\'historique.',
    'All completed recordings have been deleted.': 'Tous les enregistrements terminés ont été supprimés.', 'All upcoming scheduled jobs have been cancelled.': 'Tous les enregistrements programmés ont été annulés.',
    'DVR history has been cleared.': 'Historique des enregistrements effacé.', 'End time must be after the start time.': 'La fin doit être après le début.',
    'Please fill out all fields for manual recording.': 'Remplissez tous les champs de l\'enregistrement manuel.',
    'Could not load completed recordings.': 'Impossible de charger les enregistrements.', 'Could not load scheduled recordings.': 'Impossible de charger les enregistrements programmés.',
    'Could not play the selected recording.': 'Impossible de lire cet enregistrement.', 'Optimizing recording for seekable playback...': 'Optimisation de l\'enregistrement pour la lecture…',
    'This will cancel all upcoming scheduled recordings. This action cannot be undone.': 'Tous les enregistrements programmés seront annulés. Action irréversible.',
    'This will delete all completed, error, and cancelled jobs from your history log. This action cannot be undone and will not delete recorded files.': 'Toutes les tâches terminées, en erreur ou annulées seront retirées de l\'historique. Action irréversible ; les fichiers enregistrés sont conservés.',
    'This will permanently delete all completed recording files and remove them from your history. This action cannot be undone.': 'Tous les fichiers enregistrés seront définitivement supprimés. Action irréversible.',
    'This will permanently delete the file.': 'Le fichier sera définitivement supprimé.', 'This will not delete the file.': 'Le fichier ne sera pas supprimé.',

    // VOD
    'Search VOD...': 'Rechercher une VOD…', 'All Categories': 'Toutes les catégories', 'All Categories / Groups': 'Toutes les catégories / groupes',
    'No VOD Content Found': 'Aucune VOD trouvée', 'No movies or series were found from your active sources, or your filters match no results.': 'Aucun film ni série dans vos sources actives, ou aucun résultat pour ces filtres.',
    'Try switching categories or clearing the search box.': 'Changez de catégorie ou videz la recherche.', 'Play Movie': 'Lire le film', 'Play Episode': 'Lire l\'épisode',
    'Watch Trailer': 'Voir la bande-annonce', 'Movie Trailer': 'Bande-annonce', 'Close trailer': 'Fermer la bande-annonce', 'Release Date:': 'Sortie :', 'Genre:': 'Genre :',
    'Director:': 'Réalisation :', 'Country:': 'Pays :', 'Links:': 'Liens :', 'Loading episodes...': 'Chargement des épisodes…', 'No Seasons Available': 'Aucune saison disponible',
    'No episodes found for this season.': 'Aucun épisode pour cette saison.', 'Could not load VOD library.': 'Impossible de charger la bibliothèque VOD.',
    'Could not load series details.': 'Impossible de charger les détails de la série.', 'Failed to parse VOD library.': 'Bibliothèque VOD illisible.',
    'Failed to parse VOD library from server.': 'Bibliothèque VOD illisible.', 'Failed to parse series details.': 'Détails de la série illisibles.',
    'Failed to parse series details from server.': 'Détails de la série illisibles.', 'Open in IMDb': 'Ouvrir dans IMDb', 'Open in Letterboxd': 'Ouvrir dans Letterboxd',
    'Open in Rotten Tomatoes': 'Ouvrir dans Rotten Tomatoes', 'Open in The Movie Database (TMDB)': 'Ouvrir dans TMDB', 'Open in Trakt': 'Ouvrir dans Trakt',
    'MOVIE': 'FILM', 'SERIES': 'SÉRIE', 'VOD - Movies': 'VOD - Films', 'VOD - Series': 'VOD - Séries', 'VOD Movies': 'VOD Films', 'VOD Series': 'VOD Séries',
    'Transcoded VOD': 'VOD transcodée', 'Resume Playback': 'Reprendre la lecture',

    // Notifications (program reminders)
    'Upcoming Notifications': 'Rappels à venir', 'Past & Expired Notifications': 'Rappels passés', 'No Notifications Set': 'Aucun rappel',
    'No Past Notifications': 'Aucun rappel passé', 'Browse the TV Guide and set notifications for your favorite upcoming programs.': 'Parcourez le guide TV et ajoutez des rappels pour vos programmes.',
    'Notifications that have already triggered or expired will appear here.': 'Les rappels déjà envoyés ou expirés apparaîtront ici.',
    'Notify Me Before (minutes)': 'Me prévenir avant (minutes)', 'Set how many minutes before a program starts you\'d like to be notified.': 'Combien de minutes avant le début d\'un programme vous voulez être prévenu.',
    'Notification Actions': 'Actions des rappels', 'Delete Notification': 'Supprimer le rappel', 'Delete Notification?': 'Supprimer le rappel ?', 'Remove Notification?': 'Retirer le rappel ?',
    'Notification removed.': 'Rappel retiré.', 'Clear All Past Notifications?': 'Effacer tous les rappels passés ?', 'Past notifications cleared successfully.': 'Rappels passés effacés.',
    'Failed to clear past notifications.': 'Échec de l\'effacement des rappels passés.', 'This will remove all expired and sent notifications from your history. This action cannot be undone.': 'Tous les rappels expirés et envoyés seront effacés. Action irréversible.',
    'Force Re-subscription on This Device': 'Réabonner cet appareil', 'If you\'re not receiving notifications on this device, try re-subscribing.': 'Si vous ne recevez pas les rappels sur cet appareil, réabonnez-le.',
    'Notification lead time must be a positive number.': 'Le délai de rappel doit être un nombre positif.',
    'Cannot set notification for a program that has already started.': 'Impossible de programmer un rappel pour un programme déjà commencé.',
    'Cannot set notification due to an invalid program start time.': 'Heure de début du programme invalide.',
    'Notifications are not available inside an embedded view. Use "Open in browser" (top right) to enable them.': 'Les rappels ne fonctionnent pas dans une vue intégrée. Utilisez « Ouvrir dans le navigateur » (en haut à droite).',
    'Notifications are blocked by your browser. Please enable them manually.': 'Les notifications sont bloquées par votre navigateur. Autorisez-les manuellement.',
    'Notifications are blocked. Please enable them in site settings.': 'Les notifications sont bloquées. Autorisez-les dans les paramètres du site.',
    'Push notifications are not supported by your browser.': 'Votre navigateur ne prend pas en charge les notifications push.',
    'Brave blocks push notifications by default. Enable "Use Google services for push messaging" in brave://settings/privacy, restart Brave, then try again.': 'Brave bloque les notifications push par défaut. Activez « Utiliser les services Google pour la messagerie push » dans brave://settings/privacy, redémarrez Brave puis réessayez.',
    'Could not set up notifications: missing server key.': 'Impossible de configurer les rappels : clé serveur manquante.', 'Failed to set up notifications.': 'Échec de la configuration des rappels.',
    'Failed to set up notifications. Check browser console.': 'Échec de la configuration des rappels.', 'Failed to save subscription to server.': 'Échec de l\'enregistrement de l\'abonnement.',
    'Could not subscribe to notifications. Cannot set alert.': 'Abonnement aux rappels impossible.', 'Permission denied. Cannot set alert.': 'Autorisation refusée. Rappel impossible.',
    'Notification subscription expired. Re-subscribing automatically...': 'Abonnement expiré. Réabonnement automatique…', 'Refreshing subscription...': 'Actualisation de l\'abonnement…',
    'An error occurred loading notifications.': 'Erreur lors du chargement des rappels.', 'Native Android notifications synced!': 'Notifications Android synchronisées !',

    // Activity (admin)
    'Activity & Analytics': 'Activité et statistiques', 'Live Activity': 'Activité en direct', 'Active Streams': 'Flux actifs', 'Watch History': 'Historique de visionnage',
    'Real-time active streams across all connected devices': 'Flux actifs en temps réel sur tous les appareils', 'Active playback sessions will appear here automatically in real time.': 'Les lectures en cours apparaîtront ici en temps réel.',
    'No active streams right now': 'Aucun flux actif', 'Top Users': 'Utilisateurs les plus actifs', 'Top Watched': 'Les plus regardés', 'Server Health': 'État du serveur',
    'Check now': 'Vérifier', 'online': 'en ligne', 'Offline': 'Hors ligne', 'Checking…': 'Vérification…', 'Paused while something plays': 'En pause pendant la lecture',
    'Last check': 'Dernière vérification', 'First check tonight at': 'Première vérification cette nuit à', 'Nightly check disabled': 'Vérification nocturne désactivée',
    'Did not play during the channel check': 'Ne s’est pas lancée lors de la vérification des chaînes',
    'Channel check started. It pauses while something plays.': 'Vérification des chaînes lancée. Elle se met en pause pendant la lecture.',
    'CPU Load': 'Charge CPU', 'DVR Disk': 'Disque enregistreur', 'Last 24 Hours': '24 dernières heures', 'Last 7 Days': '7 derniers jours', 'Last 30 Days': '30 derniers jours',
    'Last 90 Days': '90 derniers jours', 'All Time': 'Depuis le début', 'Custom Range...': 'Période personnalisée…', 'All Users': 'Tous les utilisateurs', 'All Channels': 'Toutes les chaînes',
    'Search title, user, IP, platform, or profile...': 'Rechercher titre, utilisateur, IP, plateforme ou profil…', 'Reset Filters': 'Réinitialiser les filtres',
    'Export History': 'Exporter l\'historique', 'Export as CSV': 'Exporter en CSV', 'Export as JSON': 'Exporter en JSON', 'Download Filtered History': 'Télécharger l\'historique filtré',
    'Includes all rows matching active filters': 'Inclut toutes les lignes filtrées', 'Delete Mode': 'Mode suppression', 'Clear Filtered': 'Supprimer la sélection',
    'Toggle Delete Mode to remove individual or filtered history records': 'Mode suppression : retirer des entrées de l\'historique', 'Delete all history records matching current filters': 'Supprimer toutes les entrées filtrées',
    'Delete this record': 'Supprimer cette entrée', 'Columns': 'Colonnes', 'Toggle Columns': 'Colonnes', 'Rows per page:': 'Lignes par page :', 'Page Size:': 'Lignes par page :',
    'Table navigation': 'Navigation du tableau', 'Table': 'Tableau', 'Table View': 'Vue tableau', 'Cards': 'Cartes', 'Cards View': 'Vue cartes',
    'Channel / Title': 'Chaîne / titre', 'Title / Channel': 'Titre / chaîne', 'IP & Client': 'IP et client', 'IP Address': 'Adresse IP', 'Platform': 'Plateforme',
    'Platform / Client': 'Plateforme / client', 'Started': 'Début', 'Stopped': 'Arrêté', 'Stopped Time': 'Heure d\'arrêt', 'Elapsed': 'Écoulé', 'Stream Mode': 'Mode de flux',
    'Direct': 'Direct', 'Transcode': 'Transcodage', 'Transcoding': 'Transcodage', '0 Direct': '0 direct', '0 Transcode': '0 transcodage', '0 active': '0 actif',
    '0 plays': '0 lecture', '0m total': '0 min au total', 'No matching watch history found': 'Aucun historique correspondant',
    'Try adjusting your date range, media type pills, or search query.': 'Modifiez la période, le type de média ou la recherche.',
    'No user activity for this period.': 'Aucune activité sur cette période.', 'No watch data for this period.': 'Aucune donnée de visionnage sur cette période.',
    'Admin Monitor': 'Surveillance admin', 'Broadcast Message': 'Message à tous', 'Broadcast message sent!': 'Message envoyé !', 'Stop Stream': 'Arrêter le flux',
    'Terminate Stream': 'Interrompre le flux', 'Stop Stream?': 'Arrêter le flux ?', 'Stream terminated successfully.': 'Flux interrompu.',
    'Enter the broadcast message to send to all active users:': 'Message à envoyer à tous les utilisateurs connectés :',
    'Could not load activity data.': 'Impossible de charger l\'activité.', 'Delete Filtered Watch History?': 'Supprimer l\'historique filtré ?', 'History entry deleted.': 'Entrée supprimée.',
    'No history entries to delete.': 'Aucune entrée à supprimer.', 'Live Channels': 'Chaînes en direct', 'Streamer': 'Diffuseur',

    // Settings - navigation and sections
    'Settings Categories': 'Catégories de réglages', 'Configure sources, playback profiles, DVR automation, and system administration.': 'Sources, profils de lecture, enregistrement et administration.',
    'Channels & Sources': 'Chaînes et sources', 'Sources & EPG': 'Sources et EPG', 'Content & Guide': 'Contenu et guide', 'Playback & Profiles': 'Lecture et profils',
    'Streaming & DVR': 'Streaming et enregistrement', 'Users & Access': 'Utilisateurs et accès', 'System & Backup': 'Système et sauvegarde', 'Logs & Diagnostics': 'Journaux et diagnostic',
    'Logos & Posters': 'Logos et affiches', 'Administration': 'Administration', 'Navigation': 'Navigation', 'History & Logs': 'Historique et journaux',
    'M3U & Xtream Accounts': 'Comptes M3U et Xtream', 'EPG Accounts': 'Comptes EPG', 'Guide Data Sources': 'Sources du guide', 'Add M3U': 'Ajouter un M3U', 'Add EPG': 'Ajouter un EPG',
    'Manage M3U playlists, Xtream Codes accounts, and XMLTV EPG feeds.': 'Gérez les listes M3U, les comptes Xtream Codes et les guides XMLTV.',
    'Source Type': 'Type de source', 'URL': 'URL', 'URL / File Path': 'URL / chemin du fichier', 'Refresh Interval': 'Intervalle d\'actualisation', 'Last Updated': 'Dernière mise à jour',
    'Every 1 Hour': 'Toutes les heures', 'Every 4 Hours': 'Toutes les 4 heures', 'Every 12 Hours': 'Toutes les 12 heures', 'Every 24 Hours': 'Toutes les 24 heures',
    'From List': 'Depuis la liste', 'M3U Group Filter': 'Filtre de groupes M3U', 'Group Filtering': 'Filtrage des groupes', 'Select Groups': 'Choisir les groupes',
    'Select which groups to import. If none are selected, all groups will be imported.': 'Choisissez les groupes à importer. Sans sélection, tous les groupes sont importés.',
    'Refresh groups from source': 'Recharger les groupes depuis la source', 'Force refresh categories from provider': 'Forcer le rechargement des catégories',
    'Edit Source': 'Modifier la source', 'Delete Source': 'Supprimer la source', 'Delete Source?': 'Supprimer la source ?', 'Source deleted.': 'Source supprimée.', 'Source updated.': 'Source mise à jour.',
    'No M3U or Xtream Codes sources configured yet.': 'Aucune source M3U ou Xtream Codes configurée.', 'No Sources': 'Aucune source',
    'This will delete the source configuration. The downloaded file (if any) will also be removed.': 'La configuration de la source sera supprimée, ainsi que le fichier téléchargé éventuel.',
    'A file must be selected for new file-based sources.': 'Choisissez un fichier pour une source de type fichier.', 'Please enter a URL to test.': 'Saisissez une URL à tester.',
    'URL is reachable and valid!': 'URL accessible et valide !', 'Cannot refresh groups for local file sources.': 'Impossible de recharger les groupes d\'une source locale.',
    'Group filtering is not available for local file sources.': 'Le filtrage des groupes n\'est pas disponible pour les sources locales.',
    'Please enter a valid URL or XC server address before refreshing groups.': 'Saisissez une URL ou une adresse de serveur XC valide.',
    'Please enter a valid URL, XC server address, or ensure a file is selected before fetching groups.': 'Saisissez une URL ou une adresse XC valide, ou choisissez un fichier.',
    'Failed to fetch groups. Ensure URL/Source is valid.': 'Échec du chargement des groupes. Vérifiez l\'URL.', 'An error occurred while refreshing groups.': 'Erreur lors du rechargement des groupes.',
    'An error occurred while trying to fetch groups.': 'Erreur lors du chargement des groupes.',
    'Guide & EPG Preferences': 'Préférences du guide et de l\'EPG', 'Configure EPG time offsets, TV Guide search behavior, and program reminder lead times.': 'Décalage horaire de l\'EPG, recherche du guide TV et délai des rappels.',
    'EPG Timezone Correction': 'Correction du fuseau horaire de l\'EPG', 'Use this if EPG times are wrong. The server will re-parse the EPG data.': 'À utiliser si les horaires sont faux. Le serveur relira les données EPG.',
    'Auto (device time zone, follows DST)': 'Auto (fuseau de l\'appareil, heure d\'été incluse)', 'Guide Search Scope': 'Portée de la recherche', 'Control what the search bar in the TV Guide looks for.': 'Ce que la barre de recherche du guide TV examine.',
    'Player & Stream Profiles': 'Profils de lecture et de flux', 'Configure hardware acceleration, stream transcoding profiles, and HTTP User-Agent headers.': 'Accélération matérielle, profils de transcodage et en-têtes User-Agent.',
    'Active Stream Profile': 'Profil de flux actif', 'Active User Agent': 'User agent actif', 'Live Stream Format': 'Format des flux en direct', 'MPEG-TS (.ts, default)': 'MPEG-TS (.ts, défaut)',
    'HLS (.m3u8)': 'HLS (.m3u8)', 'Try HLS if live channels stop after a few seconds while VOD works.': 'Essayez HLS si les chaînes s\'arrêtent au bout de quelques secondes alors que la VOD fonctionne.',
    'Hardware Acceleration Info': 'Accélération matérielle', 'Detected Hardware/Drivers:': 'Matériel / pilotes détectés :', 'Detecting...': 'Détection…', 'Could not detect hardware.': 'Matériel non détecté.',
    'Learn more about hardware acceleration': 'En savoir plus sur l\'accélération matérielle', 'Detected GPU profiles have been added!': 'Profils GPU détectés ajoutés !',
    'For ffmpeg commands, use {userAgent} and {streamUrl} as placeholders.': 'Dans les commandes ffmpeg, utilisez {userAgent} et {streamUrl}.',
    'Example Stream Command:': 'Exemple de commande de flux :', 'Example Recording Command:': 'Exemple de commande d\'enregistrement :',
    'Chromecast Settings': 'Réglages Chromecast', 'Active Cast Profile': 'Profil de cast actif', 'Select the FFmpeg transcoding profile used when casting streams to Google Cast devices.': 'Profil de transcodage FFmpeg utilisé pour caster vers les appareils Google Cast.',
    'DVR Recording Engine': 'Moteur d\'enregistrement', 'Configure the active FFmpeg capture profile and concurrency limits for DVR recordings.': 'Profil de capture FFmpeg et nombre d\'enregistrements simultanés.',
    'Active Recording Profile': 'Profil d\'enregistrement actif', 'Maximum Simultaneous Recordings': 'Enregistrements simultanés maximum',
    'Maximum number of concurrent recordings allowed across your provider connections.': 'Nombre maximum d\'enregistrements simultanés sur vos connexions fournisseur.',
    'Schedule Padding & Storage Retention': 'Marges et conservation', 'Set default pre/post recording buffers and automatic disk cleanup for older recordings.': 'Marges avant / après par défaut et nettoyage automatique des anciens enregistrements.',
    'DVR Storage': 'Stockage des enregistrements', 'Auto-Delete Recordings Older Than': 'Supprimer les enregistrements de plus de', 'days (0 = disabled)': 'jours (0 = désactivé)',
    'Cannot delete a default Cast Profile.': 'Impossible de supprimer un profil de cast par défaut.', 'Cannot delete a default Recording Profile.': 'Impossible de supprimer un profil d\'enregistrement par défaut.',
    'Cannot delete a default Stream Profile.': 'Impossible de supprimer un profil de flux par défaut.', 'Cannot delete the default User Agent.': 'Impossible de supprimer le user agent par défaut.',
    'Cannot edit default items.': 'Les éléments par défaut ne sont pas modifiables.', 'Cannot edit default profiles.': 'Les profils par défaut ne sont pas modifiables.',
    'Cast Profile deleted.': 'Profil de cast supprimé.', 'Recording Profile deleted.': 'Profil d\'enregistrement supprimé.', 'Stream Profile deleted.': 'Profil de flux supprimé.',
    'User Agent deleted.': 'User agent supprimé.', 'Delete Cast Profile?': 'Supprimer le profil de cast ?', 'Delete Recording Profile?': 'Supprimer le profil d\'enregistrement ?',
    'Delete Stream Profile?': 'Supprimer le profil de flux ?', 'Delete User Agent?': 'Supprimer le user agent ?', 'Name and value cannot be empty.': 'Le nom et la valeur sont obligatoires.',
    'Invalid editor type.': 'Type d\'éditeur invalide.', 'Setting saved.': 'Réglage enregistré.', 'Could not parse server response after saving setting.': 'Réponse du serveur illisible après l\'enregistrement.',
    'Your settings have changed. Reloading application...': 'Vos réglages ont changé. Rechargement…',

    // Users
    'Add User': 'Ajouter un utilisateur', 'Edit User': 'Modifier l\'utilisateur', 'Save User': 'Enregistrer l\'utilisateur', 'Search users...': 'Rechercher un utilisateur…',
    'No matching users found.': 'Aucun utilisateur trouvé.', 'Manage user accounts, viewable passwords, navigation tabs, DVR permissions, and source/group channel access.': 'Comptes, mots de passe, onglets visibles, droits d\'enregistrement et accès aux chaînes.',
    'Configure account credentials, visible navigation tabs, and channel access.': 'Identifiants, onglets visibles et accès aux chaînes.', 'Account & Credentials': 'Compte et identifiants',
    'Display Name (Optional)': 'Nom affiché (facultatif)', 'Role & Privileges': 'Rôle et droits', 'User Level': 'Niveau', 'Administrator': 'Administrateur', 'Admin': 'Admin',
    'Unrestricted access to all tabs, sources, settings, and live activity monitoring.': 'Accès complet aux onglets, sources, réglages et à l\'activité en direct.',
    'Allow DVR Recording & Scheduling': 'Autoriser l\'enregistrement', 'Can schedule, stop, and delete recordings (if unchecked, DVR tab is view-only).': 'Peut programmer, arrêter et supprimer des enregistrements (sinon consultation seule).',
    'Can schedule & record DVR': 'Peut enregistrer', 'Visible Navigation Tabs': 'Onglets visibles', 'Visible Tabs': 'Onglets visibles',
    'Uncheck tabs to hide them from this user\'s navigation bar.': 'Décochez les onglets à masquer pour cet utilisateur.', 'Please enable at least one navigation tab for this user.': 'Activez au moins un onglet pour cet utilisateur.',
    'Channels & Sources Access': 'Accès aux chaînes et sources', 'User Access Group Filter': 'Filtre d\'accès par groupe', 'Allow All': 'Tout autoriser', 'Block All': 'Tout bloquer',
    'Restrict primarily by Sources & Groups. Expand a group only if you need to exclude individual channels.': 'Restreignez surtout par sources et groupes. Dépliez un groupe seulement pour exclure des chaînes précises.',
    'Expand to include/exclude specific channels in this group': 'Déplier pour inclure / exclure des chaînes de ce groupe', 'Specific channels in': 'Chaînes de',
    'Reset Channel Exclusions': 'Réinitialiser les exclusions', 'Filter sources, groups, or channels...': 'Filtrer sources, groupes ou chaînes…',
    'View current password or type to set a new one.': 'Voir le mot de passe actuel ou en saisir un nouveau.', 'Show / Hide Password': 'Afficher / masquer le mot de passe',
    'Copy Password': 'Copier le mot de passe', 'Generate Random Password': 'Générer un mot de passe', 'Use the dice icon to generate a strong password.': 'Le dé génère un mot de passe robuste.',
    'Enter password for new user...': 'Mot de passe du nouvel utilisateur…', 'Generated new password (visible in field).': 'Nouveau mot de passe généré (visible dans le champ).',
    'Password copied to clipboard!': 'Mot de passe copié !', 'Could not copy password to clipboard.': 'Impossible de copier le mot de passe.', 'Failed to copy password.': 'Échec de la copie du mot de passe.',
    'No password entered to copy.': 'Aucun mot de passe à copier.', 'Log in as this user or set a password in Edit to make it viewable': 'Connectez-vous avec ce compte ou définissez un mot de passe dans Modifier pour l\'afficher',
    'Date Joined': 'Inscrit le', 'Last Login': 'Dernière connexion', 'Failed to load users.': 'Impossible de charger les utilisateurs.', 'Could not find user data to edit.': 'Utilisateur introuvable.',
    'Delete User?': 'Supprimer l\'utilisateur ?', 'User deleted.': 'Utilisateur supprimé.',
    'Are you sure? Active streams for this user will be terminated immediately and this action cannot be undone.': 'Les flux en cours de cet utilisateur seront interrompus immédiatement. Action irréversible.',

    // Logos & posters
    'Logo & Image Cache Management': 'Logos et cache d\'images', 'Manage persistent channel logo storage, smart TVG-ID/name matching, and cached VOD posters.': 'Stockage des logos, rapprochement intelligent et cache des affiches VOD.',
    'Channel Logo Store': 'Stock de logos', 'Store Channel Logos Internally': 'Stocker les logos en local',
    'Download, validate, and serve channel logos from local disk so upstream provider outages or broken URLs never overwrite working logos with "?" placeholders.': 'Télécharge, vérifie et sert les logos depuis le disque local, pour qu\'une panne du fournisseur ne remplace jamais un logo valide par un « ? ».',
    'Smart Channel Name & TVG-ID Matching': 'Rapprochement intelligent nom / TVG-ID',
    'Automatically pair channels missing a logo with verified logos from channels sharing the same normalized name or TVG-ID (strips 4K/FHD/HD/HEVC/country prefixes).': 'Associe aux chaînes sans logo un logo vérifié d\'une chaîne de même nom ou TVG-ID (sans 4K/FHD/HD/HEVC ni préfixe de pays).',
    'Pre-download Channel Logos in Background': 'Précharger les logos en arrière-plan',
    'Recommended for standard playlists. Disable for very large lists (10,000+ channels) to only download logos lazily as you scroll.': 'Recommandé pour les listes classiques. Désactivez pour les très grandes listes (10 000+ chaînes).',
    'Check & Update Logos Now': 'Vérifier et mettre à jour les logos', 'Checking & updating logos verifies upstream URLs in the background and only replaces stored logos when a valid new image is returned.': 'Vérifie les URL en arrière-plan et ne remplace un logo stocké que si une nouvelle image valide est reçue.',
    'Checking & updating channel logos in the background...': 'Vérification des logos en arrière-plan…', 'Error checking channel logos.': 'Erreur lors de la vérification des logos.',
    'Failed to start channel logo check.': 'Impossible de lancer la vérification des logos.', 'Reset Channel Logos': 'Réinitialiser les logos', 'Failed to reset channel logos.': 'Échec de la réinitialisation des logos.',
    'Channel Logo': 'Logo de chaîne', 'Channel Coverage:': 'Couverture :', 'Stored Files:': 'Fichiers stockés :', 'Disk Usage:': 'Espace disque :', 'Validation:': 'Validation :',
    'Magic-byte verified': 'Vérifié (signature du fichier)', 'VOD Poster Cache': 'Cache des affiches VOD', 'Cached Posters:': 'Affiches en cache :', 'Clear VOD Poster Cache': 'Vider le cache des affiches',
    'Failed to clear VOD poster cache.': 'Échec du vidage du cache des affiches.',
    'Are you sure you want to delete all cached movie and series poster images (/data/image_cache)? Posters will be re-downloaded automatically as you browse VOD.': 'Supprimer toutes les affiches en cache (/data/image_cache) ? Elles seront retéléchargées pendant la navigation.',
    'Are you sure you want to delete all stored channel logo files (/data/logos)? You can click "Check & Update Logos Now" afterward to download fresh logos from your sources.': 'Supprimer tous les logos stockés (/data/logos) ? Utilisez ensuite « Vérifier et mettre à jour les logos » pour les retélécharger.',

    // Logs, system, backup
    'Server Log Management': 'Journaux du serveur', 'Configure log rotation limits, download server logs, or clear log history.': 'Rotation des journaux, téléchargement et effacement.',
    'Logs are stored in /data/logs and include all console output from the server.': 'Les journaux sont stockés dans /data/logs et contiennent toute la sortie console du serveur.',
    'Current Log Status': 'État des journaux', 'Files:': 'Fichiers :', 'Total Size:': 'Taille totale :', 'Oldest:': 'Plus ancien :', 'Max Log Files': 'Nombre maximum de fichiers',
    'Max File Size (MB)': 'Taille maximale (Mo)', 'Auto-Delete After (days)': 'Suppression auto après (jours)', '(0 = disabled)': '(0 = désactivé)', 'Download Logs': 'Télécharger les journaux',
    'Clear All Logs': 'Effacer les journaux', 'Downloading logs...': 'Téléchargement des journaux…', 'Failed to download logs.': 'Échec du téléchargement des journaux.', 'Failed to clear logs.': 'Échec de l\'effacement des journaux.',
    'Are you sure you want to delete all log files? This action cannot be undone.': 'Supprimer tous les fichiers journaux ? Action irréversible.',
    'FFmpeg & Client Diagnostics': 'Diagnostic FFmpeg et client', 'Adjust FFmpeg verbosity levels and optional browser telemetry for troubleshooting.': 'Niveau de détail FFmpeg et télémétrie du navigateur pour le dépannage.',
    'Player FFmpeg Logging Level': 'Niveau de log FFmpeg (lecteur)', 'DVR FFmpeg Logging Level': 'Niveau de log FFmpeg (enregistreur)',
    'Tell player what ffmpeg messages should be logged. Typically not changed unless debugging.': 'Messages ffmpeg journalisés pour le lecteur. À ne changer que pour le dépannage.',
    'Tell DVR what ffmpeg messages should be logged. Typically not changed unless debugging.': 'Messages ffmpeg journalisés pour l\'enregistreur. À ne changer que pour le dépannage.',
    '[debug] Log absolutely everything including debug messages': '[debug] Tout journaliser, y compris le débogage', '[error] Log all errors including handled ones': '[error] Toutes les erreurs, y compris celles gérées',
    '[info] Log info messages, warnings and errors': '[info] Informations, avertissements et erreurs', '[verbose] Log more info messages, warnings and errors': '[verbose] Plus d\'informations, avertissements et erreurs',
    '[warning] Log all warnings and errors': '[warning] Avertissements et erreurs', 'Client Debug Telemetry': 'Télémétrie de débogage client',
    'Stream client-side player lifecycle events, mobile touch diagnostics, and caller stack traces to the server log for troubleshooting.': 'Envoie au journal du serveur les événements du lecteur, les diagnostics tactiles et les traces d\'appel, pour le dépannage.',
    'System Information': 'Informations système', 'Instance network and application build details.': 'Réseau de l\'instance et version de l\'application.', 'App Version': 'Version',
    'Server Public IP Address': 'Adresse IP publique du serveur', 'RAM': 'RAM', 'Backup & Restore': 'Sauvegarde et restauration', 'Export Settings': 'Exporter les réglages',
    'Import Settings': 'Importer les réglages', 'Import Settings?': 'Importer les réglages ?', 'Export or import a full JSON snapshot of your sources, transcoding profiles, and application settings.': 'Exportez ou importez une copie JSON complète des sources, profils et réglages.',
    'This will overwrite ALL current application settings. Are you sure you want to proceed?': 'TOUS les réglages actuels seront remplacés. Continuer ?',
    'Settings imported successfully. The application will now reload to apply them.': 'Réglages importés. L\'application va se recharger.',
    'Danger Zone': 'Zone dangereuse', 'Irreversible factory reset actions.': 'Réinitialisation complète, irréversible.', 'Clear All Data & Reset': 'Tout effacer et réinitialiser',
    'Clear All Data?': 'Tout effacer ?', 'This permanently deletes all saved application data from the server and your browser cache. The page will reload.': 'Supprime définitivement toutes les données du serveur et du cache du navigateur. La page va se recharger.',
    'This will permanently delete ALL settings and files from the server and your browser cache. The page will reload.': 'Supprime définitivement TOUS les réglages et fichiers du serveur et du cache du navigateur. La page va se recharger.',
    'All data cleared. Reloading...': 'Données effacées. Rechargement…', 'Server data cleared, but failed to clear browser cache. Manual clearing might be needed.': 'Données du serveur effacées, mais pas le cache du navigateur. Videz-le manuellement.',
    'Could not initialize local cache. Data may not persist.': 'Cache local indisponible. Les données pourraient ne pas être conservées.',
    'Failed to parse server configuration.': 'Configuration du serveur illisible.',
    'Could not connect to the server. Please check your network or server status.': 'Impossible de joindre le serveur. Vérifiez votre réseau.',
    'Are you sure?': 'Êtes-vous sûr ?', 'Showing': 'Affichage',
    // DVR storage bar: "<used> of <total> used (<free> free)" is split across several text nodes
    'of': 'sur', 'used (': 'utilisés (', 'free)': 'libres)',
};

const UNITS = { Bytes: 'octets', KB: 'Ko', MB: 'Mo', GB: 'Go', TB: 'To' };

// Templated messages (English with variables) -> French
const FR_PATTERNS: Array<[RegExp, string | ((...m: string[]) => string)]> = [
    [/^Could not play stream: (.+)$/, 'Impossible de lire le flux : $1'],
    [/^Could not play file: (.+)$/, 'Impossible de lire le fichier : $1'],
    [/^Notification set for "(.+)"!$/, 'Rappel programmé pour « $1 » !'],
    [/^Notification for "(.+)" removed\.$/, 'Rappel pour « $1 » retiré.'],
    [/^"(.+)" scheduled to record\.$/, '« $1 » sera enregistré.'],
    [/^Stream interrupted\. Retrying\.\.\. \((\d+)\/(\d+)\)$/, 'Flux interrompu. Nouvel essai… ($1/$2)'],
    [/^Stream failed after (\d+) retries\. Please try another channel\.$/, 'Échec du flux après $1 essais. Essayez une autre chaîne.'],
    [/^Casting to (.+)$/, 'Cast vers $1'],
    [/^Groups refreshed successfully \((\d+) found\)\.$/, 'Groupes rechargés ($1 trouvés).'],
    [/^Deleted (\d+) history records\.$/, '$1 entrées supprimées.'],
    [/^Cleared (\d+) log file\(s\)\.$/, '$1 fichier(s) journal effacé(s).'],
    [/^Source updated successfully\.$/, 'Source mise à jour.'], [/^Source added successfully\.$/, 'Source ajoutée.'],
    [/^User updated successfully\.$/, 'Utilisateur mis à jour.'], [/^User added successfully\.$/, 'Utilisateur ajouté.'],
    [/^Direct Play enabled\.$/, 'Lecture directe activée.'], [/^Direct Play disabled\.$/, 'Lecture directe désactivée.'],
    [/^VOD Direct Play enabled\.$/, 'Lecture directe VOD activée.'], [/^VOD Direct Play disabled\.$/, 'Lecture directe VOD désactivée.'],
    [/^Player Error: (.+)$/, 'Erreur du lecteur : $1'],
    [/^Error: (.+)$/, 'Erreur : $1'],
    [/^Load '(.+)'\?$/, 'Charger « $1 » ?'],
    [/^Are you sure you want to delete the notification for "(.+)"\?$/, 'Supprimer le rappel pour « $1 » ?'],
    [/^Are you sure you want to remove the notification for "(.+)"\?$/, 'Retirer le rappel pour « $1 » ?'],
    [/^Are you sure you want to stop the live capture(.*)\?$/, 'Arrêter l\'enregistrement en cours$1 ?'],
    [/^Are you sure you want to terminate the active stream for "(.+)"\?$/, 'Interrompre le flux de « $1 » ?'],
    [/^Are you sure you want to permanently delete (\d+) watch history records? matching your current filters\?$/, 'Supprimer définitivement $1 entrée(s) d\'historique correspondant aux filtres ?'],
    [/^You can add a maximum of (\d+) players\.$/, 'Vous pouvez ajouter $1 lecteurs au maximum.'],
    [/^Copied password for "(.+)"$/, 'Mot de passe de « $1 » copié'],
    [/^Preparing (\w+) export\.\.\.$/, 'Préparation de l\'export $1…'],
    [/^Seeking to (.+)\.\.\.$/, 'Déplacement à $1…'],
    [/^An administrator has changed your channel to: (.+)$/, 'Un administrateur a changé votre chaîne : $1'],
    [/^Forced logout: (.+)$/, 'Déconnexion forcée : $1'],
    [/^Logo check complete: (\d+) updated, (\d+) smart-matched, (\d+) kept\.$/, 'Vérification des logos terminée : $1 mis à jour, $2 rapprochés, $3 conservés.'],
    [/^Setting for "(.+)" was saved, but the server response was incomplete\.$/, 'Le réglage « $1 » est enregistré, mais la réponse du serveur est incomplète.'],
    [/^Failed to fetch groups: (.*)$/, 'Échec du chargement des groupes : $1'],
    [/^Error fetching groups: (.*)$/, 'Erreur de chargement des groupes : $1'],
    [/^Initialization failed: (.*)$/, 'Échec de l\'initialisation : $1'],
    [/^Error: Could not find details for the selected item \(ID: (.+)\)\.$/, 'Erreur : détails introuvables pour cet élément (ID : $1).'],
    [/^(Stream Profile|Recording Profile|Cast Profile|User Agent) saved\.$/, '$1 enregistré.'],
    [/^Stops in ~(\d+) mins? \(at (.+)\)$/, 'Fin dans ~$1 min (à $2)'],
    [/^([\d.,]+)% Used$/, '$1 % utilisé'],
    [/^([\d.,]+) (Bytes|KB|MB|GB|TB)$/, (m, n, u) => `${n} ${UNITS[u]}`],
    [/^\(?([\d.,]+) (Bytes|KB|MB|GB|TB) free\)?$/, (m, n, u) => m.replace(/^(\(?)[\d.,]+ \w+ free(\)?)$/, `$1${n} ${UNITS[u]} libres$2`)],
];

let dict = null;
const lookup = (text) => {
    if (!dict) return null;
    const core = text.replace(/\s+/g, ' ').trim();
    if (!core || !/[A-Za-z]/.test(core)) return null;
    let out = dict[core];
    if (out === undefined) {
        for (const [re, rep] of FR_PATTERNS) {
            if (re.test(core)) { out = core.replace(re, rep as any); break; }
        }
    }
    if (out === undefined || out === core) return null;
    // keep surrounding whitespace so inline layout is unchanged
    const lead = text.match(/^\s*/)[0], trail = text.match(/\s*$/)[0];
    return lead + out + trail;
};

/** Translates a string (for code paths that do not go through the DOM, e.g. prompt()). */
export const t = (text) => (typeof text === 'string' ? (lookup(text) ?? text) : text);

// Content from sources is never translated: programme cells, channel names, details and VOD titles.
const EXCLUDE = '.programme-item, .channel-details, .theme-start-label, #details-channel, #details-title, #details-desc, ' +
    '#vod-grid, #vod-details-title, #vod-details-overview, #vod-details-genre, #vod-details-director, #vod-details-cast, ' +
    '#vod-details-country, [data-no-i18n], script, style, textarea, code, pre';
const ATTRS = ['placeholder', 'title', 'aria-label', 'alt'];

const translateElementAttrs = (el) => {
    for (const a of ATTRS) {
        const v = el.getAttribute && el.getAttribute(a);
        if (v) { const tr = lookup(v); if (tr !== null) el.setAttribute(a, tr); }
    }
};

const translateTree = (root) => {
    if (!dict || !root) return;
    if (root.nodeType === Node.TEXT_NODE) {
        const p = root.parentElement;
        if (p && !p.closest(EXCLUDE)) { const tr = lookup(root.nodeValue); if (tr !== null) root.nodeValue = tr; }
        return;
    }
    if (root.nodeType !== Node.ELEMENT_NODE) return;
    if (root.closest(EXCLUDE)) return;
    translateElementAttrs(root);
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT, {
        acceptNode: (n) => (n.nodeType === Node.ELEMENT_NODE && (n as HTMLElement).matches(EXCLUDE) ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT),
    });
    let n;
    while ((n = walker.nextNode())) {
        if (n.nodeType === Node.TEXT_NODE) {
            const tr = lookup(n.nodeValue); if (tr !== null) n.nodeValue = tr;
        } else {
            translateElementAttrs(n);
        }
    }
};

// Dates and times: follow the chosen language instead of the browser's default locale.
const patchDateLocale = (locale) => {
    for (const m of ['toLocaleDateString', 'toLocaleTimeString', 'toLocaleString']) {
        const orig = Date.prototype[m];
        Date.prototype[m] = function (locales, options) {
            const useDefault = locales === undefined || (Array.isArray(locales) && locales.length === 0);
            return orig.call(this, useDefault ? locale : locales, options);
        };
    }
};

const setupLanguageSelect = (lang) => {
    const select = document.getElementById('language-select');
    if (!select) return;
    (select as HTMLInputElement).value = lang;
    select.addEventListener('change', () => {
        setLanguage((select as HTMLInputElement).value);
        window.location.reload(); // simplest way to re-render every view in the new language
    });
};

const init = () => {
    const lang = getLanguage();
    document.documentElement.lang = lang;
    patchDateLocale(LOCALES[lang]);
    if (lang === 'fr') {
        dict = FR;
        translateTree(document.body);
        new MutationObserver((mutations) => {
            for (const m of mutations) {
                if (m.type === 'childList') m.addedNodes.forEach(translateTree);
                else if (m.type === 'characterData') translateTree(m.target);
                else if (m.type === 'attributes') {
                    const el = m.target;
                    if (!(el as HTMLElement).closest(EXCLUDE)) { const tr = lookup((el as HTMLElement).getAttribute(m.attributeName) || ''); if (tr !== null) (el as HTMLElement).setAttribute(m.attributeName, tr); }
                }
            }
        }).observe(document.body, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ATTRS });
    }
    setupLanguageSelect(lang);
};

if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init, { once: true });
else init();
