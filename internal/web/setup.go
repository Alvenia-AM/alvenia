// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"html"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/core"
	tfaddress "github.com/alvenia-am/alvenia/internal/format/terraform/address"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// typeInfo explains a repository type; every page that names a type shows these words, Summary, Detail and
// Empty being the ids of their messages.
type typeInfo struct {
	Name    meta.RepositoryType
	Icon    string
	Color   string
	Summary string
	Detail  string
	// Empty explains an empty folder of a repository of this type.
	Empty string
}

var repositoryTypes = []typeInfo{
	{
		Name:    meta.Hosted,
		Icon:    "server",
		Color:   "green",
		Summary: "type.hosted.summary",
		Detail:  "type.hosted.detail",
		Empty:   "type.hosted.empty",
	},
	{
		Name:    meta.Proxy,
		Icon:    "cloud-download",
		Color:   "orange",
		Summary: "type.proxy.summary",
		Detail:  "type.proxy.detail",
		Empty:   "type.proxy.empty",
	},
	{
		Name:    meta.Group,
		Icon:    "stack-2",
		Color:   "purple",
		Summary: "type.group.summary",
		Detail:  "type.group.detail",
	},
}

func describeType(
	t meta.RepositoryType,
) typeInfo {
	for _, info := range repositoryTypes {
		if info.Name == t {
			return info
		}
	}
	return typeInfo{Name: t, Icon: "package", Color: "secondary"}
}

func formatIcon(
	format string,
) string {
	switch format {
	case "maven2":
		return "coffee"
	case "npm":
		return "brand-npm"
	case "docker":
		return "brand-docker"
	case "pypi":
		return "brand-python"
	case "helm":
		return "wheel"
	case "go":
		return "brand-golang"
	case "gitlfs":
		return "brand-git"
	case "r":
		return "letter-r"
	case "composer":
		return "brand-php"
	case "cargo":
		return "brand-rust"
	case "nuget":
		return "brand-c-sharp"
	case "rubygems":
		return "diamond"
	case "swift":
		return "brand-swift"
	case "conda", "conan", "apt", "yum", "terraform", "alpine", "huggingface":
		return "package"
	default:
		return "file"
	}
}

// terraformRC names a repository as a registry in ~/.terraformrc, with the token for it and for the server's
// discovery document.
const terraformRC = `host "{alias}" {
  services = {
    "modules.v1"   = "{url}v1/modules/"
    "providers.v1" = "{url}v1/providers/"
  }
}

credentials "{alias}" {
  token = "alv_..."
}

credentials "{host}" {
  token = "alv_..."
}`

// terraformMirror installs every provider from the repository.
const terraformMirror = `

provider_installation {
  network_mirror {
    url = "{url}"
  }
}`

// terraformPublish uploads a module and a provider to the repository.
const terraformPublish = `tar czf vpc.tar.gz -C vpc .
curl -u me --upload-file vpc.tar.gz {module}
curl -u me --upload-file terraform-provider-tool_1.0.0_linux_amd64.zip {provider}`

// terraformModule uses a module of the repository.
const terraformModule = `module "vpc" {
  source  = "{source}"
  version = "1.0.0"
}`

// snippet is one piece of client configuration, shown with a copy button.
type snippet struct {
	// Title names the file the code goes in, as it is; TitleID is the message that says where it goes otherwise.
	Title   string
	TitleID string
	Code    string
}

// setup is how a client installs from a repository and, when it is hosted, publishes to it.
type setup struct {
	Install []snippet
	Publish []snippet
}

// hostName is host without its port nor the brackets of an IPv6 address, as .netrc names a server.
func hostName(
	host string,
) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return strings.Trim(host, "[]")
}

// hostOf is base without its scheme, as Docker addresses a registry.
func hostOf(
	base string,
) string {
	return strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://")
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9@%+=:,./_-]+$`)

// shellArg quotes s for a POSIX shell unless it is plainly safe: a published name or version, or a Host
// header, must not turn a command the user pastes into another command.
func shellArg(
	s string,
) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// clientSetup writes the configuration of repo's format for the server at base.
func clientSetup(
	base string,
	repo meta.Repository,
) setup {
	address := core.Address(repo.Organization, repo.Name)
	url := base + address
	host := hostOf(base)
	var s setup
	switch repo.Format {
	case "maven2":
		xmlURL := html.EscapeString(url)
		s.Install = []snippet{{
			Title: "~/.m2/settings.xml",
			Code: "<settings>\n  <mirrors>\n    <mirror>\n      <id>alvenia</id>\n      <mirrorOf>*</mirrorOf>\n      <url>" + xmlURL + "</url>\n    </mirror>\n  </mirrors>\n" +
				"  <servers>\n    <server>\n      <id>alvenia</id>\n      <username>me</username>\n      <password>alv_...</password>\n    </server>\n  </servers>\n</settings>",
		}}
		s.Publish = []snippet{
			{
				Title: "pom.xml",
				Code:  "<distributionManagement>\n  <repository>\n    <id>alvenia</id>\n    <url>" + xmlURL + "</url>\n  </repository>\n</distributionManagement>",
			},
			{TitleID: "setup.title.shell", Code: "mvn deploy"},
		}
	case "npm":
		s.Install = []snippet{{
			Title: ".npmrc",
			Code:  "registry=" + url + "\n//" + host + address + ":_authToken=alv_...",
		}}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "npm publish --registry " + shellArg(url)}}
	case "pypi":
		s.Install = []snippet{{
			Title: "pip.conf",
			Code:  "[global]\nindex-url = " + url + "simple/",
		}}
		// twine asks for the username and the token, which then stay out of the shell history.
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "twine upload --repository-url " + shellArg(url) + " dist/*"}}
	case "docker":
		image := imagePrefix(host, repo)
		s.Install = []snippet{{
			TitleID: "setup.title.shell",
			Code:    "docker login " + shellArg(host) + "\ndocker pull " + shellArg(image+"/library/alpine:3.20"),
		}}
		s.Publish = []snippet{{
			TitleID: "setup.title.shell",
			Code:    "docker tag my-app:1.0 " + shellArg(image+"/my-app:1.0") + "\ndocker push " + shellArg(image+"/my-app:1.0"),
		}}
	case "helm":
		s.Install = []snippet{{
			TitleID: "setup.title.shell",
			Code:    "echo \"$ALVENIA_TOKEN\" | helm repo add alvenia " + shellArg(url) + " --username me --password-stdin\nhelm install my-release alvenia/my-chart",
		}}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "helm package my-chart\ncurl -u me --upload-file my-chart-1.0.0.tgz " + shellArg(url)}}
	case "go":
		const private, module = "example.com/private", "example.com/private/lib"
		s.Install = []snippet{
			{Title: "~/.netrc", Code: "machine " + hostName(host) + " login me password alv_..."},
			{TitleID: "setup.title.shell", Code: "go env -w GOPROXY=" + shellArg(url) + " GONOSUMDB=" + private},
		}
		// The go command has no publish verb: a version's three files are the ones go mod download caches.
		s.Publish = []snippet{{
			TitleID: "setup.title.shell",
			Code: "cd \"$(go env GOMODCACHE)/cache/download/" + module + "/@v\"\n" +
				"for f in v1.0.0.info v1.0.0.mod v1.0.0.zip; do curl -u me --upload-file \"$f\" " + shellArg(url+module+"/@v/") + "; done",
		}}
	case "gitlfs":
		// A group serves downloads only: a project names the hosted repository to push its objects to.
		lfsConfig := snippet{Title: ".lfsconfig", Code: "[lfs]\n\turl = " + url + "info/lfs"}
		s.Install = []snippet{lfsConfig}
		s.Publish = []snippet{lfsConfig, {TitleID: "setup.title.shell", Code: "git lfs install\ngit lfs track '*.psd'\ngit add .gitattributes .lfsconfig\ngit push"}}
	case "r":
		s.Install = []snippet{{Title: "~/.Rprofile", Code: "options(repos = c(alvenia = " + strconv.Quote(url) + "))"}}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "R CMD build mypkg\ncurl -u me --upload-file mypkg_1.0.0.tar.gz " + shellArg(url+"src/contrib/")}}
	case "conda":
		s.Install = []snippet{{Title: "~/.condarc", Code: "channels:\n  - " + url + "\nchannel_priority: strict"}}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "curl -u me --upload-file mypkg-1.0.0-0.conda " + shellArg(url+"noarch/")}}
	case "composer":
		s.Install = []snippet{
			{Title: "composer.json", Code: "\"repositories\": [{\"type\": \"composer\", \"url\": " + strconv.Quote(url) + "}]"},
			// Composer names a server by host, and port when not the scheme's.
			{TitleID: "setup.title.shell", Code: "composer config --global " + shellArg("http-basic."+host) + " me alv_..."},
		}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "git archive --format=zip -o lib.zip v1.0.0\ncurl -u me --upload-file lib.zip " + shellArg(url+"packages/acme/lib/1.0.0.zip")}}
	case "cargo":
		// The token goes with cargo login, which a registry asking for it needs a credential provider for.
		index := strconv.Quote("sparse+" + url)
		config := "[registry]\nglobal-credential-providers = [\"cargo:token\"]\n\n[registries.alvenia]\nindex = " + index
		// Only a group, holding crates.io's crates, may stand in for crates.io.
		if repo.Type == meta.Group {
			config += "\n\n[source.crates-io]\nreplace-with = \"alvenia\"\n\n[source.alvenia]\nregistry = " + index
		}
		s.Install = []snippet{{Title: "~/.cargo/config.toml", Code: config}, {TitleID: "setup.title.shell", Code: "cargo login --registry alvenia"}}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "cargo publish --registry alvenia"}}
	case "nuget":
		s.Install = []snippet{{TitleID: "setup.title.shell", Code: "dotnet nuget add source " + shellArg(url+"index.json") + " --name alvenia --username me --password alv_... --store-password-in-clear-text"}}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "dotnet nuget push MyLib.1.0.0.nupkg --source alvenia --api-key alv_..."}}
	case "conan":
		// Conan logs in once and sends back the token it gets: Alvenia hands back the token given as password.
		s.Install = []snippet{{TitleID: "setup.title.shell", Code: "conan remote add alvenia " + shellArg(url) + "\nconan remote login alvenia me -p alv_..."}}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "conan upload 'mylib/1.0' -r alvenia"}}
	case "rubygems":
		s.Install = []snippet{
			{Title: "Gemfile", Code: "source " + strconv.Quote(url)},
			{TitleID: "setup.title.shell", Code: "bundle config set --global " + shellArg(url) + " me:alv_..."},
		}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "GEM_HOST_API_KEY=alv_... gem push mygem-1.0.0.gem --host " + shellArg(url)}}
	case "apt":
		// A hosted repository signs with its own key; a proxy passes the remote's signatures, checked with its key.
		signedBy := "Signed-By: /usr/share/keyrings/alvenia.gpg"
		key := []snippet{{TitleID: "setup.title.shell", Code: "curl -fsSL -u me " + shellArg(url+"public.key") + " | sudo gpg --dearmor -o /usr/share/keyrings/alvenia.gpg"}}
		if repo.Type == meta.Proxy {
			signedBy = "# The keyring of the remote's distribution, Debian's for the quick start's proxy.\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg"
			key = nil
		}
		s.Install = append(key,
			snippet{Title: "/etc/apt/sources.list.d/alvenia.sources", Code: "Types: deb\nURIs: " + url + "\nSuites: bookworm\nComponents: main\n" + signedBy},
			// Without its scheme, a machine line matches https only.
			snippet{Title: "/etc/apt/auth.conf.d/alvenia.conf", Code: "machine " + url + " login me password alv_..."},
			// The file holds a token: only root reads it.
			snippet{TitleID: "setup.title.shell", Code: "sudo chmod 600 /etc/apt/auth.conf.d/alvenia.conf"},
		)
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "curl -u me --upload-file mypkg_1.0.0_amd64.deb " + shellArg(url+"mypkg_1.0.0_amd64.deb?distribution=bookworm")}}
	case "yum":
		// A hosted repository signs its repomd.xml; a proxy's packages keep their distribution's signatures, whose
		// key the system has already.
		check := "repo_gpgcheck=1\ngpgkey=" + url + "public.key"
		if repo.Type == meta.Proxy {
			check = "gpgcheck=1"
		}
		s.Install = []snippet{
			{Title: "/etc/yum.repos.d/alvenia.repo", Code: "[alvenia]\nname=Alvenia\nbaseurl=" + url + "\nusername=me\npassword=alv_...\n" + check},
			// The file holds a token: only root reads it.
			{TitleID: "setup.title.shell", Code: "sudo chmod 600 /etc/yum.repos.d/alvenia.repo"},
		}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "curl -u me --upload-file mypkg-1.0-1.x86_64.rpm " + shellArg(url+"mypkg-1.0-1.x86_64.rpm")}}
	case "huggingface":
		// huggingface_hub, and the libraries on it, read the endpoint and the token from the environment.
		env := "export HF_ENDPOINT=" + shellArg(strings.TrimSuffix(url, "/")) + "\nexport HF_TOKEN=alv_...\n"
		s.Install = []snippet{
			{TitleID: "setup.title.shell", Code: env + "hf download acme/llm"},
			{Title: "Python", Code: "from huggingface_hub import snapshot_download\nsnapshot_download(\"acme/llm\")"},
		}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: env + "hf upload acme/llm ./model"}}
	case "swift":
		s.Install = []snippet{
			{TitleID: "setup.title.shell", Code: "swift package-registry set " + shellArg(url) + "\nswift package-registry login " + shellArg(url) + " --username me --token alv_..."},
			{Title: "Package.swift", Code: `dependencies: [.package(id: "acme.LinkedList", from: "1.0.0")]`},
		}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "swift package-registry publish acme.LinkedList 1.0.0 --url " + shellArg(url)}}
	case "alpine":
		// apk takes credentials in a repository's address only; it reads <folder>/<architecture>/APKINDEX.tar.gz.
		credentialed := strings.Replace(url, "://", "://me:alv_...@", 1)
		s.Install = []snippet{{Title: "/etc/apk/repositories", Code: credentialed + "v3.21/main"}}
		if repo.Type == meta.Hosted {
			// Each key keys/ lists, a retiring one too, goes under the name its signatures give.
			keys := shellArg(credentialed + "keys/")
			s.Install = append(s.Install, snippet{TitleID: "setup.title.shell", Code: "wget -qO- " + keys + " | while read k; do wget -qO /etc/apk/keys/\"$k\" " + keys + "\"$k\"; done"})
		}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "curl -u me --upload-file tree-2.1.1-r0.apk " + shellArg(url+"v3.21/main/x86_64/tree-2.1.1-r0.apk")}}
	case "terraform":
		// The host block names the repository as a registry of its own; the server's discovery document reaches it
		// too, its namespace carrying the organization and the repository.
		// A host name takes no underscore, which a repository name may hold.
		alias := strings.ReplaceAll(repo.Name, "_", "-") + ".alvenia"
		fill := strings.NewReplacer("{alias}", alias, "{url}", url, "{host}", host)
		config := fill.Replace(terraformRC)
		// A proxy or a group serves every provider in its registry's place; a hosted repository serves its own
		// through the host block, the others coming from their registries.
		if repo.Type != meta.Hosted {
			config += fill.Replace(terraformMirror)
		}
		s.Install = []snippet{
			{Title: "~/.terraformrc", Code: config},
			{TitleID: "setup.title.main-tf-host", Code: strings.NewReplacer("{source}", alias+"/acme/vpc/aws").Replace(terraformModule)},
		}
		// Names that would not split back, or not make a namespace, leave the host block alone.
		if namespace, ok := tfaddress.Join(repo.Organization, repo.Name, "acme"); ok {
			s.Install = append(s.Install, snippet{TitleID: "setup.title.main-tf-plain", Code: strings.NewReplacer("{source}", host+"/"+namespace+"/vpc/aws").Replace(terraformModule)})
		}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: strings.NewReplacer(
			"{module}", shellArg(url+"modules/acme/vpc/aws/1.0.0.tar.gz"),
			"{provider}", shellArg(url+"providers/acme/tool/1.0.0/terraform-provider-tool_1.0.0_linux_amd64.zip"),
		).Replace(terraformPublish)}}
	default:
		s.Install = []snippet{{TitleID: "setup.title.shell", Code: "curl -u me -O " + shellArg(url+"path/to/file.tar.gz")}}
		s.Publish = []snippet{{TitleID: "setup.title.shell", Code: "curl -u me --upload-file file.tar.gz " + shellArg(url+"path/to/file.tar.gz")}}
	}
	if repo.Type != meta.Hosted {
		s.Publish = nil
	}
	return s
}

// versionSetup is how a client fetches one file: its package version when the format names one, and the file itself.
func versionSetup(
	base string,
	repo meta.Repository,
	c *meta.ComponentKey,
	download string,
) []snippet {
	var out []snippet
	if c != nil {
		switch repo.Format {
		case "maven2":
			out = append(out, snippet{
				Title: "pom.xml",
				Code: "<dependency>\n  <groupId>" + html.EscapeString(c.Namespace) + "</groupId>\n  <artifactId>" + html.EscapeString(c.Name) +
					"</artifactId>\n  <version>" + html.EscapeString(c.Version) + "</version>\n</dependency>",
			})
		case "npm":
			name := c.Name
			if c.Namespace != "" {
				name = "@" + strings.TrimPrefix(c.Namespace, "@") + "/" + c.Name
			}
			out = appendCommand(out, "npm install", name+"@"+c.Version)
		case "pypi":
			out = appendCommand(out, "pip install", c.Name+"=="+c.Version)
		case "docker":
			ref := ":" + c.Version
			if strings.HasPrefix(c.Version, "sha256:") {
				ref = "@" + c.Version
			}
			out = appendCommand(out, "docker pull", imagePrefix(hostOf(base), repo)+"/"+c.Name+ref)
		case "helm":
			// The version is the value of --version, never read as an option of its own.
			out = append(out, snippet{TitleID: "setup.title.shell", Code: "helm pull " + shellArg("alvenia/"+c.Name) + " --version " + shellArg(c.Version)})
		case "go":
			out = appendCommand(out, "go get", c.Name+"@"+c.Version)
		case "r":
			// install.packages takes the newest version a repository lists; the name is quoted twice, for R then
			// for the shell.
			out = append(out, snippet{TitleID: "setup.title.shell-newest", Code: "Rscript -e " + shellArg("install.packages("+strconv.Quote(c.Name)+")")})
		case "conda":
			// The version is <version>-<build>: conda pins both with name=version=build.
			out = appendCommand(out, "conda install", c.Name+"="+strings.Replace(c.Version, "-", "=", 1))
		case "composer":
			out = appendCommand(out, "composer require", c.Name+":"+c.Version)
		case "cargo":
			// Out of a group, the crate is not found in crates.io's place.
			command := "cargo add"
			if repo.Type != meta.Group {
				command = "cargo add --registry alvenia"
			}
			out = appendCommand(out, command, c.Name+"@"+c.Version)
		case "nuget":
			out = appendVersioned(out, "dotnet add package", c.Name, c.Version)
		case "conan":
			out = appendCommand(out, "conan install --requires", c.Name+"/"+c.Version)
		case "rubygems":
			out = appendVersioned(out, "bundle add", c.Name, c.Version)
		case "apt":
			out = appendCommand(out, "sudo apt-get install", c.Name+"="+c.Version)
		case "yum":
			out = appendCommand(out, "sudo dnf install", c.Name+"-"+c.Version)
		case "alpine":
			out = appendCommand(out, "apk add", c.Name+"="+c.Version)
		}
	}
	return append(out, snippet{TitleID: "setup.title.this-file", Code: "curl -u me -O " + shellArg(download)})
}

// imagePrefix is what an image of the Docker repository is named under, the registry's host first.
func imagePrefix(
	host string,
	repo meta.Repository,
) string {
	return host + "/" + repo.QualifiedName()
}

// readsAsOption reports whether a published value would read as an option of a command: quoting cannot stop a
// name such as "--index-url=..." from changing what the command does.
func readsAsOption(
	values ...string,
) bool {
	return slices.ContainsFunc(values, func(v string) bool {
		return strings.HasPrefix(v, "-")
	})
}

// appendCommand adds "command operand" to snippets, unless the operand would read as an option.
func appendCommand(
	snippets []snippet,
	command string,
	operand string,
) []snippet {
	if readsAsOption(operand) {
		return snippets
	}
	return append(snippets, snippet{TitleID: "setup.title.shell", Code: command + " " + shellArg(operand)})
}

// appendVersioned adds "command name --version version" to snippets, unless either would read as an option, as
// appendCommand does.
func appendVersioned(
	snippets []snippet,
	command string,
	name string,
	version string,
) []snippet {
	if readsAsOption(name, version) {
		return snippets
	}
	return append(snippets, snippet{TitleID: "setup.title.shell", Code: command + " " + shellArg(name) + " --version " + shellArg(version)})
}

// guideFormat is one tab of the guide: the setup of a format, on example repository names.
type guideFormat struct {
	Format  string
	Label   string
	Group   string
	Hosted  string
	Install []snippet
	Publish []snippet
}

// guideFormats is a tab per format, groups telling which formats offer groups.
func guideFormats(
	base string,
	groups func(string) bool,
) []guideFormat {
	formats := []struct{ format, label string }{
		{"maven2", "Maven"},
		{"npm", "npm"},
		{"pypi", "PyPI"},
		{"docker", "Docker"},
		{"helm", "Helm"},
		{"go", "Go modules"},
		{"gitlfs", "Git LFS"},
		{"r", "R"},
		{"conda", "Conda"},
		{"composer", "Composer"},
		{"cargo", "Cargo"},
		{"nuget", "NuGet"},
		{"conan", "Conan"},
		{"rubygems", "RubyGems"},
		{"apt", "APT"},
		{"yum", "Yum and dnf"},
		{"terraform", "Terraform and OpenTofu"},
		{"alpine", "Alpine and apk"},
		{"swift", "Swift Package Manager"},
		{"huggingface", "Hugging Face"},
		{"raw", "Raw files"},
	}
	// The repositories of the examples of a format without public registry, hence without quick start.
	examples := map[string]admin.StarterNames{
		"helm":   {Hosted: "charts", Group: "charts-all"},
		"gitlfs": {Hosted: "lfs", Group: "lfs-all"},
		"raw":    {Hosted: "files", Group: "files-all"},
		"swift":  {Hosted: "swift", Group: "swift-all"},
	}
	out := make([]guideFormat, 0, len(formats))
	for _, f := range formats {
		// The examples are the names the quick start creates.
		names, ok := admin.StarterNamesFor(f.format)
		if !ok {
			names = examples[f.format]
		}
		example := meta.Repository{Organization: meta.DefaultOrganization, Format: f.format}
		example.Name, example.Type = names.Hosted, meta.Hosted
		hosted := clientSetup(base, example)
		// A format without group installs from its hosted repository, its proxy being a second source.
		install := hosted.Install
		if groups(f.format) {
			example.Name, example.Type = names.Group, meta.Group
			install = clientSetup(base, example).Install
		} else {
			names.Group = ""
		}
		out = append(out, guideFormat{
			Format:  f.format,
			Label:   f.label,
			Group:   names.Group,
			Hosted:  names.Hosted,
			Install: install,
			Publish: hosted.Publish,
		})
	}
	return out
}
