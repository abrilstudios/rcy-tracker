#include <algorithm>
#include <cmath>
#include <filesystem>
#include <fstream>
#include <iostream>
#include <sstream>
#include <stdexcept>
#include "S950Headless.h"
#include "MiniJson.h"
#include "WavIO.h"
namespace fs = std::filesystem;
using namespace s950::headless;
using namespace std;

string readFile(const fs::path& p) {
    ifstream f(p, ios::binary);
    if (!f) throw runtime_error("Cannot open " + p.string());
    return string(istreambuf_iterator<char>(f), {});
}
int integer(const Json& j, string k, int lo, int hi) {
    double x = j.getNumber(k, -1);
    if (!(x >= lo && x <= hi && floor(x)==x)) throw runtime_error("Invalid or missing " + k);
    return int(x);
}
struct Bus {
    fs::path path;
    string events;
    int block=-1, count=0;
};
void append(Bus& b, const Json& e, int sample) {
    if (sample/4096 != b.block) { b.block=sample/4096; b.count=0; }
    if (++b.count > 200) throw runtime_error("Atlantis exceeds 200 events per channel per 4096 frames");
    string t=e.getString("type");
    ostringstream s;
    s << R"({"sample":)" << sample << R"(,"type":")" << t << '"';
    size_t fields=3;
    if (t=="note_on" || t=="note_off") {
        s << R"(,"note":)" << integer(e,"note",0,127);
        ++fields;
        if (t=="note_on") {
            s << R"(,"velocity":)" << integer(e,"velocity",1,127);
            ++fields;
        }
    } else if (t=="pitch_bend" || t=="modwheel" || t=="aftertouch") {
        s << R"(,"value":)" << integer(e,"value",0,t=="pitch_bend"?16383:127);
        ++fields;
    } else if (t!="all_notes_off") throw runtime_error("Unsupported event " + t);
    if (e.obj.size()!=fields) throw runtime_error("Unexpected event fields");
    if (!b.events.empty()) b.events += ",\n";
    b.events += s.str()+"}";
}
int main(int argc, char** argv) try {
    if (argc<3 || argc>4 || (argc==4 && string(argv[3])!="--stems"))
        throw runtime_error("Usage: rcy-render plan.json new-output-dir [--stems]");
    fs::path src=fs::absolute(argv[1]), dest=argv[2];
    Json j;
    string err;
    if (!parseJson(readFile(src),j,err)) throw runtime_error(err);
    int sr=integer(j,"sample_rate",8000,192000), frames=integer(j,"frames",1,536870907);
    map<int,Bus> buses;
    auto programs=j.get("programs"), events=j.get("events");
    if (!programs || !programs->isArray() || !events || !events->isArray() || j.obj.size()!=4)
        throw runtime_error("Expected sample_rate, frames, programs and events");
    for (auto& p:programs->arr) {
        int ch=integer(p,"channel",1,16);
        if (buses.count(ch) || p.obj.size()!=2) throw runtime_error("Invalid program mapping");
        auto path=src.parent_path()/p.getString("path");
        if (!fs::is_regular_file(path)) throw runtime_error("Missing program " + path.string());
        buses[ch].path=path;
    }
    if (buses.empty()) throw runtime_error("No programs");
    int last=-1;
    for (auto& e:events->arr) {
        int ch=integer(e,"channel",1,16), at=integer(e,"sample",0,frames-1);
        if (!buses.count(ch)) throw runtime_error("Unmapped channel " + to_string(ch));
        if (at<last) throw runtime_error("Events must be in playback order");
        last=at;
        append(buses.at(ch),e,at);
    }
    fs::path tmp=dest.string()+".partial";
    if (fs::exists(dest) || !fs::create_directory(tmp)) throw runtime_error("Use a fresh output directory");
    try {
        vector<float> L(frames),R(frames),l,r;
        auto save=[&](string name,auto& a,auto& b){
            auto file=tmp/(name+".wav");
            if (!writeWav(file.string(),a.data(),b.data(),frames,sr,true,err) ||
                fs::file_size(file)!=44+8ULL*frames) throw runtime_error("WAV write failed "+err);
        };
        for (auto& [ch,b]:buses) {
            string trace="["+b.events+"]", name="ch"+to_string(ch);
            RenderOptions opt;
            opt.programDir=b.path.parent_path().string();
            opt.sampleRate=sr;
            opt.numFrames=frames;
            if (!renderOffline(readFile(b.path),trace,{},opt,l,r,err))
                throw runtime_error(name+" "+err);
            ofstream f(tmp/(name+".json"));
            f << trace << endl;
            if (!f) throw runtime_error("Trace write failed");
            if (argc==4) save(name,l,r);
            for (int i=0;i<frames;i++) { L[i]+=l[i]; R[i]+=r[i]; }
        }
        float peak=0;
        for (int i=0;i<frames;i++) {
            if (!isfinite(L[i]) || !isfinite(R[i])) throw runtime_error("Nonfinite audio");
            peak=max({peak,abs(L[i]),abs(R[i])});
        }
        save("mix",L,R);
        fs::rename(tmp,dest);
        cout << "{\"frames\":" << frames << ",\"events\":" << events->arr.size()
             << ",\"peak\":" << peak << "}" << endl;
    } catch (...) { fs::remove_all(tmp); throw; }
    return 0;
} catch(const exception& e) { cerr << e.what() << endl; return 1; }
