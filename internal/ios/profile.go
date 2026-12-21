package ios

import (
	"fmt"
	"sort"
	"strings"
)

// Daemons a headless dev/test simulator does not need. All labels are
// prefixed with "com.apple." (see Labels). Grouped so --except can retain a
// whole category (--keep retains individual labels). Deliberately NOT listed
// (kept running): assistantd, gamed, sharingd — disabling them leaks memory or
// breaks XCUITest / share sheets.
var categories = map[string][]string{
	"widgets":      {"chronod", "liveactivitiesd", "navd", "linkd"},
	"siri":         {"assistant_cdmd", "assistant_service", "siriactionsd", "siriinferenced", "siriknowledged", "sirittsd", "corespeechd", "voiced", "voicebankingd", "intelligenceplatformd", "intelligencecontextd", "intelligenceflowd", "intelligencetasksd", "generativeexperiencesd", "knowledgeconstructiond", "naturallanguaged", "textunderstandingd", "modelcatalogd", "modelmanagerd", "mlhostd", "mlruntimed", "suggestd", "parsecd", "parsec-fbf", "proactiveeventtrackerd"},
	"search":       {"searchd", "searchtoold", "spotlightknowledged", "spotlightknowledged.updater", "corespotlightservice"},
	"icloud":       {"appleaccountd", "appleaccounttransparencyd", "akd", "amsaccountsd", "amsengagementd", "amsondevicestoraged", "cloudd", "cloudphotod", "ckdiscretionaryd", "cloudsettingssyncagent", "bird", "syncdefaultsd", "cdpd", "sosd", "SecureBackupDaemon", "protectedcloudstorage.protectedcloudkeysyncing", "icloudmailagent", "icloudsubscriptionoptimizerd", "communicationtrustd", "accountsd.sync", "akd.sync", "ckdiscretionaryd.sync", "cloudd.sync", "cloudphotod.sync", "FileProvider.sync", "nsurlsessiond.sync", "syncdefaultsd.sync", "biomesyncd", "coredatad", "cksharingmanagementd", "messagesescrowd", "synapse.contentlinkingd", "keychainsharingmessagingd", "ids.IDSCredentialsAgent", "idsfoundation.IDSRemoteURLConnectionAgent", "and", "bookdatastored"},
	"store":        {"appstored", "appstorecomponentsd", "apsd", "itunescloudd", "itunesstored", "storekitd", "passd", "financed", "videosubscriptionsd", "assetsubscriptiond", "musicd"},
	"pim":          {"email.maild", "exchangesyncd", "dataaccess.dataaccessd", "calaccessd", "remindd", "contactsd", "contacts.postersyncd", "peopled"},
	"web":          {"SafariBookmarksSyncAgent", "Safari.History", "Safari.passwordbreachd", "Safari.SafeBrowsing.Service", "safarifetcherd", "WebBookmarks.webbookmarksd", "webkit.adattributiond", "webkit.webpushd", "webprivacyd", "swcd"},
	"family":       {"familycircled", "FamilyControlsAgent", "familynotification", "asktod", "ScreenTimeAgent", "ScreenTimeSettingsAgent", "UsageTrackingAgent"},
	"health":       {"healthd", "healthappd", "healthcontentd", "healtheventsd", "healthrecordsd", "finhealthd", "homed", "homeeventsd", "fitcore", "fitcore.session", "fitnesscoachingd", "fitnessintelligenced", "activityawardsd", "activitysharingd"},
	"photos":       {"photoanalysisd", "photosface", "mediaanalysisd", "mediaanalysisd.service", "mediastream.mstreamd", "medialibraryd", "assetsd", "assetsd.nebulad"},
	"media":        {"donotdisturbd", "mediaremoted", "imageplaygroundd", "shazamd", "shazameventsd", "translationd", "mediaartworkd", "photos.ImageConversionService", "photos.VideoConversionService"},
	"apps":         {"newsd", "weatherd", "Maps.mapssyncd", "Maps.mapspushd", "Maps.geocorrectiond", "maps.destinationd", "jetpackassetd", "tipsd", "gamesaved", "GameController.gamecontrollerd", "callintelligenced", "handwritingd", "speechmaintenanced", "remoteappintentsd", "toolkitd", "reversetemplated", "progressd", "CarPlayApp", "mdt", "backgroundassets.user"},
	"messaging":    {"identityservicesd", "ids_simd", "imautomatichistorydeletionagent", "imcore.imtransferagent", "facetimemessagestored", "telephonyutilities.callservicesd"},
	"connectivity": {"rapportd", "companiond", "carkitd", "wcd", "tvremoted", "avatarsd", "stickersd", "sociallayerd", "announced", "findmy.findmylocated", "CMFSyncAgent", "avconferenced", "devicesharingd", "midiserver.sim"},
	"telemetry":    {"ap.adprivacyd", "ap.promotedcontentd", "diagnosticextensionsd", "feedbackd", "rtcreportingd", "securityuploadd", "geoanalyticsd", "triald", "followupd", "purplebuddy.budd", "devicecheckd", "ValidUpdater", "diagnosticd", "privacyaccountingd", "coresymbolicationd", "aslmanager", "eligibilityd", "featureaccessd"},
	"mdm":          {"remotemanagementd", "RemoteManagementAgent", "managedassetsd", "dmd", "devicemanagementclient.mdmd", "devicemanagementclient.mdmuserd", "devicemanagementclient.managedappsd", "devicemanagementclient.teslad", "mobile.MCInstall", "managedappdistributiond", "applicensedeliveryd"},
	"watch":        {"nanotimekitcompaniond", "nanoregistrylaunchd", "nanoprefsyncd.2", "nanobackupd", "nexusd", "tzlinkd"},
	"location":     {"routined"},
	"other":        {"merchantd", "coreidvd", "businessservicesd", "deviceaccessd", "replicatord", "ind", "storagedatad", "StatusKitAgent", "countryd", "managedconfiguration.passcodenagd", "accessibility.axassetsd", "ClipServices.clipserviced", "localizationswitcherd", "DeviceConfigurationAgent", "deviceconfigurationd", "sensorkitd", "safetycheckd", "relatived", "recentsd", "AssetCacheLocatorService", "fileindexerd", "filederivatived", "aps.tcpdump.en0", "aps.tcpdump.pdp_ip0", "usbsmartcardreaderd", "ctkd", "idcredd", "BarcodeSupport.BarcodeNotificationService", "DataDetectorsSourceAccess", "ABDatabaseDoctor", "DesktopServicesHelper", "GSSCred", "EscrowSecurityAlert", "AppSSODaemon", "certui.relay", "assessmentagent", "splashboard", "quicklook.ThumbnailsAgent", "uikit.eyedropperd", "mobileassetd"},
}

// ValidateOptions validates category names in except (case-insensitive,
// whitespace-trimmed) and returns an error listing valid categories on any
// unknown name.
func ValidateOptions(except, keep []string) error {
	for _, raw := range except {
		c := strings.ToLower(strings.TrimSpace(raw))
		if c == "" {
			continue
		}
		if _, ok := categories[c]; !ok {
			return fmt.Errorf("unknown iOS category %q (valid: %s)", strings.TrimSpace(raw), strings.Join(Categories(), ", "))
		}
	}
	_ = keep
	return nil
}

// LabelCount counts unique managed labels without formatting or sorting
// hundreds of full launchd names for the profiles command.
func LabelCount() int {
	seen := make(map[string]struct{}, labelCapacity())
	for _, labels := range categories {
		for _, label := range labels {
			seen[label] = struct{}{}
		}
	}
	return len(seen)
}

func labelCapacity() int {
	n := 0
	for _, labels := range categories {
		n += len(labels)
	}
	return n
}

// AllLabels returns the sorted union of all managed launchd labels.
func AllLabels() []string {
	return Labels(nil, nil)
}

// Labels returns the sorted, de-duplicated full launchd labels to disable,
// skipping whole categories in except (case-insensitive) and individual labels
// in keep.
func Labels(except, keep []string) []string {
	skipCat := map[string]bool{}
	for _, c := range except {
		if norm := strings.ToLower(strings.TrimSpace(c)); norm != "" {
			skipCat[norm] = true
		}
	}
	skipLabel := map[string]bool{}
	for _, l := range keep {
		norm := strings.TrimSpace(l)
		if norm == "" {
			continue
		}
		skipLabel[norm] = true
		if !strings.HasPrefix(norm, "com.apple.") {
			skipLabel["com.apple."+norm] = true
		}
	}
	n := labelCapacity()
	seen := make(map[string]bool, n)
	out := make([]string, 0, n)
	for cat, ls := range categories {
		if skipCat[cat] {
			continue
		}
		for _, l := range ls {
			full := "com.apple." + l
			if !seen[full] && !skipLabel[full] {
				seen[full] = true
				out = append(out, full)
			}
		}
	}
	sort.Strings(out)
	return out
}

// Categories lists category names in sorted order (for --help and validation).
func Categories() []string {
	out := make([]string, 0, len(categories))
	for c := range categories {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}
